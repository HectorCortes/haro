package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// RetentionPolicy bounds how long and how much bundle evidence is retained.
type RetentionPolicy struct {
	Days  int
	Bytes int64
}

const (
	DefaultRetentionDays  = 30
	DefaultRetentionBytes = 256 * 1024 * 1024
)

// DefaultRetentionPolicy returns the supervised bundle defaults.
func DefaultRetentionPolicy() RetentionPolicy {
	return RetentionPolicy{Days: DefaultRetentionDays, Bytes: DefaultRetentionBytes}
}

// Normalize applies defaults to omitted policy fields and rejects invalid
// explicit limits.
func (p RetentionPolicy) Normalize() (RetentionPolicy, error) {
	if p.Days == 0 {
		p.Days = DefaultRetentionDays
	}
	if p.Bytes == 0 {
		p.Bytes = DefaultRetentionBytes
	}
	if p.Days < 1 {
		return RetentionPolicy{}, errors.New("retention days must be positive")
	}
	if p.Bytes < 1 {
		return RetentionPolicy{}, errors.New("retention bytes must be positive")
	}
	return p, nil
}

type bundlesRepo struct{ store *SQLiteStore }

type fakeBundlesRepo struct{ s *FakeStore }

type bundleManifestEntry struct {
	Ordinal    int    `json:"ordinal"`
	Category   string `json:"category"`
	Path       string `json:"path"`
	SourcePath bool   `json:"source_path"`
	SHA256     string `json:"sha256"`
	Size       int64  `json:"size"`
}

// BundleManifestSHA256 computes the canonical digest over ordered entry
// identities, never over mutable source paths or database row order.
func BundleManifestSHA256(entries []BundleEntry) string {
	manifest := make([]bundleManifestEntry, len(entries))
	for i, entry := range entries {
		manifest[i] = bundleManifestEntry{
			Ordinal: i, Category: entry.Category, Path: entry.Path, SourcePath: entry.SourcePath,
			SHA256: entry.SHA256, Size: entry.Size,
		}
	}
	data, _ := json.Marshal(manifest)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validateBundle(bundle *Bundle) error {
	if bundle == nil || strings.TrimSpace(bundle.ID) == "" {
		return errors.New("bundle id is required")
	}
	var total int64
	for i := range bundle.Entries {
		entry := &bundle.Entries[i]
		if entry.Ordinal != i {
			return fmt.Errorf("bundle entry ordinal %d does not match %d", entry.Ordinal, i)
		}
		if entry.Category == "" || entry.SHA256 == "" {
			return fmt.Errorf("bundle entry %d has incomplete identity", i)
		}
		if entry.Size != int64(len(entry.Bytes)) {
			return fmt.Errorf("bundle entry %d size does not match frozen bytes", i)
		}
		sum := sha256.Sum256(entry.Bytes)
		if entry.SHA256 != hex.EncodeToString(sum[:]) {
			return fmt.Errorf("bundle entry %d digest does not match frozen bytes", i)
		}
		total += entry.Size
	}
	if bundle.TotalBytes != total {
		return fmt.Errorf("bundle total size %d does not match entries %d", bundle.TotalBytes, total)
	}
	if bundle.ManifestSHA256 != BundleManifestSHA256(bundle.Entries) {
		return errors.New("bundle manifest digest does not match entries")
	}
	return nil
}

func cloneBundle(bundle *Bundle) *Bundle {
	if bundle == nil {
		return nil
	}
	cp := *bundle
	cp.Entries = make([]BundleEntry, len(bundle.Entries))
	for i, entry := range bundle.Entries {
		cp.Entries[i] = entry
		cp.Entries[i].Bytes = append([]byte(nil), entry.Bytes...)
	}
	if bundle.Admission != nil {
		receipt := cloneBundleReceipt(bundle.Admission)
		cp.Admission = &receipt
	}
	return &cp
}

func cloneBundleReceipt(receipt *BundleReceipt) BundleReceipt {
	if receipt == nil {
		return BundleReceipt{}
	}
	cp := *receipt
	cp.Entries = append([]BundleEntryReceipt(nil), receipt.Entries...)
	return cp
}

func validateBundleReceipt(bundle *Bundle, receipt *BundleReceipt) error {
	if bundle == nil || receipt == nil {
		return errors.New("bundle and receipt are required")
	}
	if receipt.BundleID != bundle.ID || receipt.ManifestSHA256 != bundle.ManifestSHA256 {
		return errors.New("bundle receipt identity mismatch")
	}
	if len(receipt.Entries) != len(bundle.Entries) {
		return errors.New("bundle receipt entry count mismatch")
	}
	for i, got := range receipt.Entries {
		want := bundle.Entries[i]
		if got.Ordinal != i || got.Category != want.Category || got.Path != want.Path || got.SourcePath != want.SourcePath ||
			got.SHA256 != want.SHA256 || got.Size != want.Size {
			return fmt.Errorf("bundle receipt entry %d mismatch", i)
		}
	}
	return validateBundle(bundle)
}

func (r *bundlesRepo) Put(ctx context.Context, bundle *Bundle) error {
	if err := validateBundle(bundle); err != nil {
		return err
	}
	if bundle.CreatedAt == "" {
		bundle.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if r.store.tx == nil {
		return r.store.WithTx(ctx, func(tx Store) error { return tx.Bundles().Put(ctx, bundle) })
	}
	_, err := r.store.exec(ctx, `INSERT INTO bundles(id, manifest_sha256, created_at, total_bytes, admitted_at, receipt_json) VALUES (?, ?, ?, ?, NULL, NULL)`, bundle.ID, bundle.ManifestSHA256, bundle.CreatedAt, bundle.TotalBytes)
	if err != nil {
		return normalizeSQLiteError(err)
	}
	for _, entry := range bundle.Entries {
		if _, err := r.store.exec(ctx, `INSERT INTO bundle_entries(bundle_id, ordinal, category, logical_path, source_path, sha256, size_bytes, bytes) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, bundle.ID, entry.Ordinal, entry.Category, entry.Path, entry.SourcePath, entry.SHA256, entry.Size, entry.Bytes); err != nil {
			return normalizeSQLiteError(err)
		}
	}
	return nil
}

func (r *bundlesRepo) Get(ctx context.Context, id string) (*Bundle, error) {
	row := r.store.queryRow(ctx, `SELECT id, manifest_sha256, created_at, total_bytes, admitted_at, receipt_json FROM bundles WHERE id = ?`, id)
	var bundle Bundle
	var admittedAt, receiptJSON sql.NullString
	if err := row.Scan(&bundle.ID, &bundle.ManifestSHA256, &bundle.CreatedAt, &bundle.TotalBytes, &admittedAt, &receiptJSON); err != nil {
		return nil, normalizeSQLiteError(err)
	}
	rows, err := r.store.query(ctx, `SELECT ordinal, category, logical_path, source_path, sha256, size_bytes, bytes FROM bundle_entries WHERE bundle_id = ? ORDER BY ordinal`, id)
	if err != nil {
		return nil, normalizeSQLiteError(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var entry BundleEntry
		if err := rows.Scan(&entry.Ordinal, &entry.Category, &entry.Path, &entry.SourcePath, &entry.SHA256, &entry.Size, &entry.Bytes); err != nil {
			return nil, normalizeSQLiteError(err)
		}
		bundle.Entries = append(bundle.Entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, normalizeSQLiteError(err)
	}
	if admittedAt.Valid {
		receipt := BundleReceipt{BundleID: bundle.ID, ManifestSHA256: bundle.ManifestSHA256, AdmittedAt: admittedAt.String}
		if receiptJSON.Valid && receiptJSON.String != "" {
			if err := json.Unmarshal([]byte(receiptJSON.String), &receipt); err != nil {
				return nil, fmt.Errorf("decode bundle receipt: %w", err)
			}
		}
		bundle.Admission = &receipt
	}
	return &bundle, nil
}

func (r *bundlesRepo) Admit(ctx context.Context, receipt *BundleReceipt) error {
	bundle, err := r.Get(ctx, receiptID(receipt))
	if err != nil {
		return err
	}
	if err := validateBundleReceipt(bundle, receipt); err != nil {
		return err
	}
	receiptCopy := cloneBundleReceipt(receipt)
	if receiptCopy.AdmittedAt == "" {
		receiptCopy.AdmittedAt = time.Now().UTC().Format(time.RFC3339)
	}
	receiptJSON, err := json.Marshal(receiptCopy)
	if err != nil {
		return err
	}
	_, err = r.store.exec(ctx, `UPDATE bundles SET admitted_at = ?, receipt_json = ? WHERE id = ?`, receiptCopy.AdmittedAt, string(receiptJSON), bundle.ID)
	if err != nil {
		return normalizeSQLiteError(err)
	}
	return nil
}

func receiptID(receipt *BundleReceipt) string {
	if receipt == nil {
		return ""
	}
	return receipt.BundleID
}

type retentionCandidate struct {
	id         string
	createdAt  time.Time
	totalBytes int64
	referenced bool
	orphaned   bool
}

func (r *bundlesRepo) Prune(ctx context.Context, now time.Time, policy RetentionPolicy) (int, error) {
	normalized, err := policy.Normalize()
	if err != nil {
		return 0, err
	}
	if r.store.tx == nil {
		var removed int
		err := r.store.WithTx(ctx, func(tx Store) error {
			removed, err = tx.Bundles().Prune(ctx, now, normalized)
			return err
		})
		return removed, err
	}
	rows, err := r.store.query(ctx, `SELECT b.id, b.created_at, b.total_bytes,
		EXISTS (SELECT 1 FROM managed_sessions ms WHERE ms.bundle_id = b.id),
		EXISTS (SELECT 1 FROM managed_sessions ms WHERE ms.bundle_id = b.id AND ms.state = 'orphaned')
		FROM bundles b`)
	if err != nil {
		return 0, normalizeSQLiteError(err)
	}
	defer func() { _ = rows.Close() }()
	var candidates []retentionCandidate
	var total int64
	cutoff := now.UTC().AddDate(0, 0, -normalized.Days)
	for rows.Next() {
		var candidate retentionCandidate
		var created string
		if err := rows.Scan(&candidate.id, &created, &candidate.totalBytes, &candidate.referenced, &candidate.orphaned); err != nil {
			return 0, normalizeSQLiteError(err)
		}
		candidate.createdAt, err = time.Parse(time.RFC3339, created)
		if err != nil {
			return 0, fmt.Errorf("parse bundle created_at: %w", err)
		}
		total += candidate.totalBytes
		if !candidate.referenced && !candidate.orphaned {
			candidates = append(candidates, candidate)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, normalizeSQLiteError(err)
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].createdAt.Equal(candidates[j].createdAt) {
			return candidates[i].id < candidates[j].id
		}
		return candidates[i].createdAt.Before(candidates[j].createdAt)
	})
	selected := make(map[string]bool)
	for _, candidate := range candidates {
		if candidate.createdAt.Before(cutoff) {
			selected[candidate.id] = true
			total -= candidate.totalBytes
		}
	}
	if total > normalized.Bytes {
		for _, candidate := range candidates {
			if total <= normalized.Bytes {
				break
			}
			if selected[candidate.id] {
				continue
			}
			selected[candidate.id] = true
			total -= candidate.totalBytes
		}
	}
	removed := 0
	for id := range selected {
		if _, err := r.store.exec(ctx, `DELETE FROM bundle_entries WHERE bundle_id = ?`, id); err != nil {
			return removed, normalizeSQLiteError(err)
		}
		result, err := r.store.exec(ctx, `DELETE FROM bundles WHERE id = ?`, id)
		if err != nil {
			return removed, normalizeSQLiteError(err)
		}
		if n, _ := result.RowsAffected(); n == 1 {
			removed++
		}
	}
	return removed, nil
}

func (r *fakeBundlesRepo) Put(_ context.Context, bundle *Bundle) error {
	if err := validateBundle(bundle); err != nil {
		return err
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if _, exists := r.s.bundles[bundle.ID]; exists {
		return fmt.Errorf("%w: UNIQUE constraint failed: bundles.id", ErrUniqueViolation)
	}
	if bundle.CreatedAt == "" {
		bundle.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	r.s.bundles[bundle.ID] = cloneBundle(bundle)
	return nil
}

func (r *fakeBundlesRepo) Get(_ context.Context, id string) (*Bundle, error) {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	bundle, ok := r.s.bundles[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneBundle(bundle), nil
}

func (r *fakeBundlesRepo) Admit(_ context.Context, receipt *BundleReceipt) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	bundle, ok := r.s.bundles[receiptID(receipt)]
	if !ok {
		return ErrNotFound
	}
	if err := validateBundleReceipt(bundle, receipt); err != nil {
		return err
	}
	copy := cloneBundleReceipt(receipt)
	if copy.AdmittedAt == "" {
		copy.AdmittedAt = time.Now().UTC().Format(time.RFC3339)
	}
	bundle.Admission = &copy
	return nil
}

func (r *fakeBundlesRepo) Prune(_ context.Context, now time.Time, policy RetentionPolicy) (int, error) {
	normalized, err := policy.Normalize()
	if err != nil {
		return 0, err
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	cutoff := now.UTC().AddDate(0, 0, -normalized.Days)
	var candidates []*Bundle
	var total int64
	for _, bundle := range r.s.bundles {
		total += bundle.TotalBytes
		referenced, orphaned := false, false
		for _, session := range r.s.managedSessions {
			if session.BundleID == bundle.ID {
				referenced = true
				orphaned = orphaned || session.State == ManagedSessionOrphaned
			}
		}
		if !referenced && !orphaned {
			candidates = append(candidates, bundle)
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].CreatedAt == candidates[j].CreatedAt {
			return candidates[i].ID < candidates[j].ID
		}
		return candidates[i].CreatedAt < candidates[j].CreatedAt
	})
	selected := make(map[string]bool)
	for _, bundle := range candidates {
		created, parseErr := time.Parse(time.RFC3339, bundle.CreatedAt)
		if parseErr != nil {
			return 0, parseErr
		}
		if created.Before(cutoff) {
			selected[bundle.ID] = true
			total -= bundle.TotalBytes
		}
	}
	for _, bundle := range candidates {
		if total <= normalized.Bytes {
			break
		}
		if selected[bundle.ID] {
			continue
		}
		selected[bundle.ID] = true
		total -= bundle.TotalBytes
	}
	for id := range selected {
		delete(r.s.bundles, id)
	}
	return len(selected), nil
}
