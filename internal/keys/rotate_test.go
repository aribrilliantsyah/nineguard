package keys_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"nineguard/internal/db"
	"nineguard/internal/keys"
)

func newRotateTestManager(t *testing.T) *keys.Manager {
	t.Helper()
	database, err := db.InitDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return keys.NewManager(database, "")
}

func TestRotateKeyKeepsIdentity(t *testing.T) {
	mgr := newRotateTestManager(t)

	old, err := mgr.CreateKeyWithOptions("Rot", keys.CreateKeyOptions{
		ModelAccessMode: "custom",
		AllowedModels:   []string{"gpt-4o"},
		QuotaMode:       "model",
		ModelQuotas: []keys.ModelQuota{
			{ModelID: "gpt-4o", QuotaLimit: 1000, QuotaPeriod: "weekly"},
		},
	})
	if err != nil {
		t.Fatalf("CreateKeyWithOptions: %v", err)
	}

	if _, ok := mgr.ValidateClientKey(old.RawKey); !ok {
		t.Fatalf("expected initial ValidateClientKey to succeed")
	}

	rot, err := mgr.RotateKey(old.ID)
	if err != nil {
		t.Fatalf("RotateKey: %v", err)
	}
	if rot.ID != old.ID {
		t.Errorf("rot.ID = %q, want %q", rot.ID, old.ID)
	}
	if rot.Name != "Rot" {
		t.Errorf("rot.Name = %q, want %q", rot.Name, "Rot")
	}
	if rot.RawKey == old.RawKey {
		t.Errorf("rot.RawKey did not change from %q", old.RawKey)
	}
	if !strings.HasPrefix(rot.RawKey, "sk-ng-") {
		t.Errorf("rot.RawKey = %q, want prefix sk-ng-", rot.RawKey)
	}

	if _, ok := mgr.ValidateClientKey(old.RawKey); ok {
		t.Errorf("expected old key to fail ValidateClientKey immediately")
	}
	got, ok := mgr.ValidateClientKey(rot.RawKey)
	if !ok {
		t.Fatalf("expected rotated key to pass ValidateClientKey")
	}
	if got.ID != old.ID {
		t.Errorf("validated ID = %q, want %q", got.ID, old.ID)
	}

	quotas, err := mgr.GetModelQuotas(old.ID)
	if err != nil {
		t.Fatalf("GetModelQuotas: %v", err)
	}
	if len(quotas) != 1 || quotas[0].ModelID != "gpt-4o" || quotas[0].QuotaLimit != 1000 {
		t.Errorf("quotas = %+v, want single gpt-4o/1000 row", quotas)
	}
}

func TestRotateKeyDisabledStaysDisabled(t *testing.T) {
	mgr := newRotateTestManager(t)

	old, err := mgr.CreateKeyWithOptions("DisabledRot", keys.CreateKeyOptions{})
	if err != nil {
		t.Fatalf("CreateKeyWithOptions: %v", err)
	}
	if err := mgr.ToggleKey(old.ID, false); err != nil {
		t.Fatalf("ToggleKey(false): %v", err)
	}

	rot, err := mgr.RotateKey(old.ID)
	if err != nil {
		t.Fatalf("RotateKey: %v", err)
	}
	if _, ok := mgr.ValidateClientKey(rot.RawKey); ok {
		t.Errorf("expected disabled rotated key to fail ValidateClientKey")
	}

	if err := mgr.ToggleKey(old.ID, true); err != nil {
		t.Fatalf("ToggleKey(true): %v", err)
	}
	if _, ok := mgr.ValidateClientKey(rot.RawKey); !ok {
		t.Errorf("expected re-enabled rotated key to pass ValidateClientKey")
	}
}

func TestRotateKeyUnknown(t *testing.T) {
	mgr := newRotateTestManager(t)

	_, err := mgr.RotateKey("nope")
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("RotateKey(nope) err = %v, want sql.ErrNoRows", err)
	}
}
