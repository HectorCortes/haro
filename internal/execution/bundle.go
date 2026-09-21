package execution

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/HectorCortes/haro/internal/store"
)

// BundleSource is either inline frozen content or a path contained by Root.
type BundleSource struct {
	Name  string
	Path  string
	Bytes []byte
}

// BundleInput describes the semantic order used to freeze a managed-session
// bundle: instructions, skills, required artifacts, prior context, fallback.
type BundleInput struct {
	ID                string
	Root              string
	Instructions      *BundleSource
	Skills            []BundleSource
	RequiredArtifacts []BundleSource
	PriorContext      []BundleSource
	FallbackContext   []BundleSource
}

var ErrBundleAdmission = errors.New("bundle admission rejected")

// FreezeBundle materializes contained bytes and computes their receipt.
func FreezeBundle(input BundleInput) (*store.Bundle, error) {
	if input.Instructions == nil && len(input.Skills) == 0 && len(input.RequiredArtifacts) == 0 && len(input.PriorContext) == 0 && len(input.FallbackContext) == 0 {
		return nil, fmt.Errorf("%w: bundle has no entries", ErrBundleAdmission)
	}
	var entries []store.BundleEntry
	appendSources := func(category string, sources []BundleSource) error {
		for _, source := range sources {
			data, path, err := freezeSource(input.Root, source)
			if err != nil {
				return fmt.Errorf("%s %q: %w", category, source.Name, err)
			}
			sum := sha256.Sum256(data)
			entries = append(entries, store.BundleEntry{
				Ordinal: len(entries), Category: category, Path: path, SourcePath: source.Path != "",
				SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data)), Bytes: data,
			})
		}
		return nil
	}
	if input.Instructions != nil {
		if err := appendSources("instructions", []BundleSource{*input.Instructions}); err != nil {
			return nil, err
		}
	}
	if err := appendSources("skill", input.Skills); err != nil {
		return nil, err
	}
	if err := appendSources("required_artifact", input.RequiredArtifacts); err != nil {
		return nil, err
	}
	if err := appendSources("prior_context", input.PriorContext); err != nil {
		return nil, err
	}
	if err := appendSources("fallback_context", input.FallbackContext); err != nil {
		return nil, err
	}
	manifest := store.BundleManifestSHA256(entries)
	id := input.ID
	if id == "" {
		id = manifest
	}
	var total int64
	for _, entry := range entries {
		total += entry.Size
	}
	return &store.Bundle{
		ID: id, ManifestSHA256: manifest, CreatedAt: time.Now().UTC().Format(time.RFC3339),
		TotalBytes: total, Entries: entries,
	}, nil
}

// VerifyBundleAdmission checks the receipt against an immutable bundle.
func VerifyBundleAdmission(bundle *store.Bundle, receipt *store.BundleReceipt) error {
	if bundle == nil || receipt == nil {
		return fmt.Errorf("%w: bundle and receipt are required", ErrBundleAdmission)
	}
	if bundle.ID == "" || receipt.BundleID != bundle.ID || receipt.ManifestSHA256 != bundle.ManifestSHA256 {
		return fmt.Errorf("%w: bundle identity mismatch", ErrBundleAdmission)
	}
	if bundle.ManifestSHA256 != store.BundleManifestSHA256(bundle.Entries) {
		return fmt.Errorf("%w: manifest drift", ErrBundleAdmission)
	}
	if len(receipt.Entries) != len(bundle.Entries) {
		return fmt.Errorf("%w: mandatory-entry omission or excess", ErrBundleAdmission)
	}
	for i, entry := range bundle.Entries {
		sum := sha256.Sum256(entry.Bytes)
		digest := hex.EncodeToString(sum[:])
		got := receipt.Entries[i]
		if entry.Ordinal != i || entry.SHA256 != digest || entry.Size != int64(len(entry.Bytes)) ||
			got.Ordinal != i || got.Category != entry.Category || got.Path != entry.Path || got.SourcePath != entry.SourcePath ||
			got.SHA256 != digest || got.Size != int64(len(entry.Bytes)) {
			return fmt.Errorf("%w: entry %d drift", ErrBundleAdmission, i)
		}
	}
	return nil
}

// VerifyBundleAdmissionAt additionally rechecks every source-backed entry
// against its contained path. Inline context remains immutable bundle data and
// has no source path to re-read.
func VerifyBundleAdmissionAt(root string, bundle *store.Bundle, receipt *store.BundleReceipt) error {
	if err := VerifyBundleAdmission(bundle, receipt); err != nil {
		return err
	}
	for _, entry := range bundle.Entries {
		if !entry.SourcePath {
			continue
		}
		data, path, err := freezeSource(root, BundleSource{Path: entry.Path})
		if err != nil {
			return fmt.Errorf("%w: source %q: %v", ErrBundleAdmission, entry.Path, err)
		}
		sum := sha256.Sum256(data)
		if path != entry.Path || hex.EncodeToString(sum[:]) != entry.SHA256 || int64(len(data)) != entry.Size {
			return fmt.Errorf("%w: source drift at %q", ErrBundleAdmission, entry.Path)
		}
	}
	return nil
}

// PersistAndAdmitBundle stores the frozen bytes and commits its exact receipt
// only after optional source-backed admission succeeds.
func PersistAndAdmitBundle(ctx context.Context, s store.Store, root string, bundle *store.Bundle) (*store.BundleReceipt, error) {
	receipt := NewBundleReceipt(bundle)
	if err := VerifyBundleAdmissionAt(root, bundle, receipt); err != nil {
		return nil, err
	}
	if err := s.Bundles().Put(ctx, bundle); err != nil {
		return nil, err
	}
	if err := s.Bundles().Admit(ctx, receipt); err != nil {
		return nil, err
	}
	return receipt, nil
}

// NewBundleReceipt creates the admission identity without copying mutable
// source bytes into the receipt.
func NewBundleReceipt(bundle *store.Bundle) *store.BundleReceipt {
	if bundle == nil {
		return nil
	}
	receipt := &store.BundleReceipt{BundleID: bundle.ID, ManifestSHA256: bundle.ManifestSHA256, AdmittedAt: time.Now().UTC().Format(time.RFC3339)}
	for _, entry := range bundle.Entries {
		receipt.Entries = append(receipt.Entries, store.BundleEntryReceipt{
			Ordinal: entry.Ordinal, Category: entry.Category, Path: entry.Path, SourcePath: entry.SourcePath, SHA256: entry.SHA256, Size: entry.Size,
		})
	}
	return receipt
}

func freezeSource(root string, source BundleSource) ([]byte, string, error) {
	if source.Path == "" {
		return append([]byte(nil), source.Bytes...), source.Name, nil
	}
	if root == "" {
		return nil, "", errors.New("bundle root is required for path sources")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return nil, "", err
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return nil, "", fmt.Errorf("resolve root: %w", err)
	}
	pathAbs, err := filepath.Abs(filepath.Join(rootAbs, filepath.Clean(source.Path)))
	if err != nil {
		return nil, "", err
	}
	rel, err := filepath.Rel(rootAbs, pathAbs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return nil, "", errors.New("path escapes bundle root")
	}
	pathReal, err := filepath.EvalSymlinks(pathAbs)
	if err != nil {
		return nil, "", fmt.Errorf("resolve source: %w", err)
	}
	realRel, err := filepath.Rel(rootReal, pathReal)
	if err != nil || realRel == ".." || strings.HasPrefix(realRel, ".."+string(filepath.Separator)) || filepath.IsAbs(realRel) {
		return nil, "", errors.New("symlink escapes bundle root")
	}
	info, err := os.Stat(pathReal)
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() {
		return nil, "", errors.New("bundle source is not a regular file")
	}
	data, err := os.ReadFile(pathReal)
	if err != nil {
		return nil, "", err
	}
	return data, filepath.ToSlash(filepath.Clean(rel)), nil
}
