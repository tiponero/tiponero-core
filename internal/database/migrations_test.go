package database

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestMigrateNullableConfirmationsRebuildsLegacyTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	legacy := `
	CREATE TABLE user (
		id TEXT PRIMARY KEY,
		username TEXT UNIQUE NOT NULL,
		password_hash TEXT NOT NULL,
		display_name TEXT,
		bio TEXT,
		avatar_url TEXT,
		totp_secret TEXT,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE TABLE widget (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL REFERENCES user(id),
		name TEXT NOT NULL,
		mode TEXT NOT NULL DEFAULT 'donation',
		theme TEXT NOT NULL DEFAULT 'system',
		show_stats INTEGER NOT NULL DEFAULT 1,
		preset_amounts TEXT,
		button_text TEXT DEFAULT 'Donate',
		custom_message TEXT DEFAULT 'Your support is appreciated!',
		thank_you_message TEXT DEFAULT 'Thank you for your donation!',
		primary_color TEXT DEFAULT '#ff6600',
		redirect_url TEXT,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		confirmations INTEGER NOT NULL DEFAULT -1,
		price_fiat REAL NOT NULL DEFAULT 0,
		price_currency TEXT NOT NULL DEFAULT '',
		goal_amount REAL NOT NULL DEFAULT 0,
		goal_currency TEXT NOT NULL DEFAULT 'XMR',
		goal_deadline INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE "transaction" (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL REFERENCES user(id),
		widget_id TEXT REFERENCES widget(id) ON DELETE SET NULL,
		subaddress TEXT NOT NULL UNIQUE,
		subaddress_index INTEGER NOT NULL,
		amount INTEGER,
		received_amount INTEGER NOT NULL DEFAULT 0,
		fiat_amount REAL,
		fiat_currency TEXT,
		status TEXT NOT NULL DEFAULT 'pending',
		confirmations INTEGER DEFAULT 0,
		is_payment INTEGER NOT NULL DEFAULT 0,
		donor_name TEXT,
		note TEXT,
		tx_hash TEXT,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		confirmed_at INTEGER,
		expires_at INTEGER NOT NULL,
		description TEXT,
		redirect_url TEXT,
		callback_url TEXT,
		metadata TEXT,
		confirmations_required INTEGER NOT NULL DEFAULT -1,
		is_test INTEGER NOT NULL DEFAULT 0,
		reverted_at INTEGER NOT NULL DEFAULT 0
	);
	INSERT INTO user (id, username, password_hash, created_at, updated_at) VALUES ('u1', 'admin', 'hash', 1, 1);
	INSERT INTO widget (id, user_id, name, created_at, updated_at, confirmations) VALUES
		('w1', 'u1', 'Inherit', 1, 1, -1),
		('w2', 'u1', 'Explicit zero', 1, 1, 0);
	INSERT INTO "transaction" (id, user_id, widget_id, subaddress, subaddress_index, amount, fiat_amount, status, created_at, updated_at, confirmed_at, expires_at, confirmations_required) VALUES
		('t1', 'u1', 'w1', 'sub1', 1, 100, 0, 'pending', 1, 1, 0, 9999999999, -1),
		('t2', 'u1', 'w2', 'sub2', 2, 100, 0, 'pending', 1, 1, 0, 9999999999, 0);
	`
	if _, err := raw.Exec(legacy); err != nil {
		t.Fatalf("create legacy schema: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	db, err := NewDB(path)
	if err != nil {
		t.Fatalf("NewDB: %v", err)
	}
	defer func() { _ = db.Close() }()

	w1, err := db.GetWidget("w1")
	if err != nil {
		t.Fatalf("GetWidget w1: %v", err)
	}
	if w1.Confirmations != nil {
		t.Fatalf("w1 confirmations = %v, want nil", *w1.Confirmations)
	}
	w2, err := db.GetWidget("w2")
	if err != nil {
		t.Fatalf("GetWidget w2: %v", err)
	}
	if w2.Confirmations == nil || *w2.Confirmations != 0 {
		t.Fatalf("w2 confirmations = %v, want 0", w2.Confirmations)
	}

	t1, err := db.GetTransaction("t1")
	if err != nil {
		t.Fatalf("GetTransaction t1: %v", err)
	}
	if t1.ConfirmationsRequired != nil {
		t.Fatalf("t1 confirmations_required = %v, want nil", *t1.ConfirmationsRequired)
	}
	if !t1.WidgetID.Valid || t1.WidgetID.String != "w1" {
		t.Fatalf("t1 widget link lost: %+v", t1.WidgetID)
	}
	t2, err := db.GetTransaction("t2")
	if err != nil {
		t.Fatalf("GetTransaction t2: %v", err)
	}
	if t2.ConfirmationsRequired == nil || *t2.ConfirmationsRequired != 0 {
		t.Fatalf("t2 confirmations_required = %v, want 0", t2.ConfirmationsRequired)
	}

	var fkViolations int
	if err := db.conn.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fkViolations); err != nil {
		t.Fatalf("foreign_key_check: %v", err)
	}
	if fkViolations != 0 {
		t.Fatalf("foreign key violations after migration: %d", fkViolations)
	}

	zero := 0
	created := &Widget{
		UserID:        "u1",
		Name:          "New",
		Mode:          ModeDonation,
		Confirmations: &zero,
		ButtonText:    "Donate",
		PrimaryColor:  "#ff6600",
		Theme:         ThemeSystem,
		ShowStats:     true,
		CreatedAt:     2,
		UpdatedAt:     2,
	}
	if err := db.CreateWidget(created); err != nil {
		t.Fatalf("CreateWidget with pointer confirmations: %v", err)
	}
	got, err := db.GetWidget(created.ID)
	if err != nil {
		t.Fatalf("GetWidget created: %v", err)
	}
	if got.Confirmations == nil || *got.Confirmations != 0 {
		t.Fatalf("created confirmations = %v, want 0", got.Confirmations)
	}
}
