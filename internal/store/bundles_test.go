package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/HectorCortes/haro/internal/execution"
	"github.com/HectorCortes/haro/internal/store"
)

func TestFreezeBundleUsesSemanticOrderAndExactReceipt(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "skill-a.md"), []byte("skill a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "skill-b.md"), []byte("skill b"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "required.txt"), []byte("required"), 0o600); err != nil {
		t.Fatal(err)
	}

	bundle, err := execution.FreezeBundle(execution.BundleInput{
		ID:   "bundle-order",
		Root: root,
		Instructions: &execution.BundleSource{
			Name:  "instructions",
			Bytes: []byte("follow exactly"),
		},
		Skills: []execution.BundleSource{
			{Name: "skill-a", Path: "skill-a.md"},
			{Name: "skill-b", Path: "skill-b.md"},
		},
		RequiredArtifacts: []execution.BundleSource{{Name: "input", Path: "required.txt"}},
		PriorContext:      []execution.BundleSource{{Name: "prior", Bytes: []byte("prior")}},
		FallbackContext:   []execution.BundleSource{{Name: "fallback", Bytes: []byte("fallback")}},
	})
	if err != nil {
		t.Fatalf("FreezeBundle: %v", err)
	}
	if bundle.ID != "bundle-order" || len(bundle.Entries) != 6 {
		t.Fatalf("bundle = %+v, want six ordered entries", bundle)
	}
	wantCategories := []string{"instructions", "skill", "skill", "required_artifact", "prior_context", "fallback_context"}
	for i, want := range wantCategories {
		if bundle.Entries[i].Ordinal != i || bundle.Entries[i].Category != want {
			t.Fatalf("entry %d = %+v, want ordinal/category %d/%q", i, bundle.Entries[i], i, want)
		}
		if bundle.Entries[i].SHA256 == "" || bundle.Entries[i].Size != int64(len(bundle.Entries[i].Bytes)) {
			t.Fatalf("entry %d lacks exact byte identity: %+v", i, bundle.Entries[i])
		}
	}
	if bundle.ManifestSHA256 == "" || bundle.TotalBytes != 49 {
		t.Fatalf("manifest/size = %q/%d, want digest/49", bundle.ManifestSHA256, bundle.TotalBytes)
	}

	receipt := receiptFor(bundle)
	if err := execution.VerifyBundleAdmission(bundle, &receipt); err != nil {
		t.Fatalf("VerifyBundleAdmission: %v", err)
	}
	bundle.Entries[1].Bytes[0] = 'X'
	if err := execution.VerifyBundleAdmission(bundle, &receipt); err == nil {
		t.Fatal("changed frozen bytes were admitted")
	}
	if err := os.WriteFile(filepath.Join(root, "skill-a.md"), []byte("drifted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := execution.VerifyBundleAdmissionAt(root, bundle, &receipt); err == nil {
		t.Fatal("source drift was admitted")
	}
}

func TestFreezeBundleRejectsEscapingSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	outsidePath := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsidePath, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsidePath, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	_, err := execution.FreezeBundle(execution.BundleInput{
		Root:   root,
		Skills: []execution.BundleSource{{Name: "escape", Path: "escape"}},
	})
	if err == nil {
		t.Fatal("escaping symlink was accepted")
	}
}

func TestBundleRepositoryParityAndOrphanProtectedRetention(t *testing.T) {
	for _, name := range []string{"fake", "sqlite"} {
		t.Run(name, func(t *testing.T) {
			s, cleanup := newStoreBackend(t, name)
			defer cleanup()
			ctx := context.Background()
			old := &store.Bundle{
				ID:         "bundle-old",
				CreatedAt:  "2020-01-01T00:00:00Z",
				Entries:    []store.BundleEntry{{Ordinal: 0, Category: "instructions", Path: "instructions", SHA256: digest("old"), Size: 3, Bytes: []byte("old")}},
				TotalBytes: 3,
			}
			protected := &store.Bundle{
				ID:         "bundle-orphan",
				CreatedAt:  "2020-01-02T00:00:00Z",
				Entries:    []store.BundleEntry{{Ordinal: 0, Category: "instructions", Path: "instructions", SHA256: digest("keep"), Size: 4, Bytes: []byte("keep")}},
				TotalBytes: 4,
			}
			old.ManifestSHA256 = store.BundleManifestSHA256(old.Entries)
			protected.ManifestSHA256 = store.BundleManifestSHA256(protected.Entries)
			for _, b := range []*store.Bundle{old, protected} {
				if err := s.Bundles().Put(ctx, b); err != nil {
					t.Fatalf("Put %s: %v", b.ID, err)
				}
			}
			oldReceipt := receiptFor(old)
			if err := s.Bundles().Admit(ctx, &oldReceipt); err != nil {
				t.Fatalf("Admit: %v", err)
			}
			admitted, err := s.Bundles().Get(ctx, old.ID)
			if err != nil || admitted.Admission == nil {
				t.Fatalf("admitted bundle = %+v, err=%v", admitted, err)
			}
			if err := createManagedSessionFixture(ctx, s, protected.ID); err != nil {
				t.Fatalf("create orphan fixture: %v", err)
			}
			if err := s.ManagedSessions().Create(ctx, &store.ManagedSession{
				ID: "orphan-session", AttemptID: "attempt-session", BundleID: protected.ID,
				AdapterName: "acp-generic", State: store.ManagedSessionOrphaned,
				CreatedAt: "2020-01-02T00:00:00Z", LeaseExpiresAt: "2020-01-02T00:01:00Z",
			}); err != nil {
				t.Fatalf("create orphan session: %v", err)
			}
			removed, err := s.Bundles().Prune(ctx, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), store.RetentionPolicy{Days: 30, Bytes: 1})
			if err != nil {
				t.Fatalf("Prune: %v", err)
			}
			if removed != 1 {
				t.Fatalf("removed = %d, want one unreferenced bundle", removed)
			}
			if _, err := s.Bundles().Get(ctx, old.ID); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("old bundle = %v, want ErrNotFound", err)
			}
			if _, err := s.Bundles().Get(ctx, protected.ID); err != nil {
				t.Fatalf("orphan bundle was not protected: %v", err)
			}
		})
	}
}

func receiptFor(b *store.Bundle) store.BundleReceipt {
	receipt := store.BundleReceipt{BundleID: b.ID, ManifestSHA256: b.ManifestSHA256, AdmittedAt: "2025-01-01T00:00:00Z"}
	for _, entry := range b.Entries {
		receipt.Entries = append(receipt.Entries, store.BundleEntryReceipt{
			Ordinal: entry.Ordinal, Category: entry.Category, Path: entry.Path, SourcePath: entry.SourcePath, SHA256: entry.SHA256, Size: entry.Size,
		})
	}
	return receipt
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
