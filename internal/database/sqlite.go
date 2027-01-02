package database

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	_ "github.com/mattn/go-sqlite3"
)

type DB struct {
	conn *sql.DB
}

func NewDB(path string) (*DB, error) {
	conn, err := sql.Open("sqlite3", sqliteDSN(path))
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	if _, err := conn.Exec("PRAGMA journal_mode=WAL"); err != nil {
		return nil, fmt.Errorf("failed to enable WAL: %w", err)
	}

	db := &DB{conn: conn}

	if err := db.initSchema(); err != nil {
		return nil, fmt.Errorf("failed to initialize schema: %w", err)
	}

	if err := db.migrate(); err != nil {
		return nil, fmt.Errorf("failed to migrate schema: %w", err)
	}

	return db, nil
}

func (db *DB) initSchema() error {
	const uuidv4 = `(lower(hex(randomblob(4)) || '-' || hex(randomblob(2)) || '-4' || substr(hex(randomblob(2)),2) || '-' || substr('89ab',abs(random())%4+1,1) || substr(hex(randomblob(2)),2) || '-' || hex(randomblob(6))))`

	schema := `
	CREATE TABLE IF NOT EXISTS user (
		id TEXT PRIMARY KEY DEFAULT ` + uuidv4 + `,
		username TEXT UNIQUE NOT NULL,
		password_hash TEXT NOT NULL,
		display_name TEXT,
		bio TEXT,
		avatar_url TEXT,
		totp_secret TEXT,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	);

	CREATE TABLE IF NOT EXISTS widget (
		id TEXT PRIMARY KEY DEFAULT ` + uuidv4 + `,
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
		updated_at INTEGER NOT NULL
	);

	CREATE TABLE IF NOT EXISTS "transaction" (
		id TEXT PRIMARY KEY DEFAULT ` + uuidv4 + `,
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
		expires_at INTEGER NOT NULL
	);

	CREATE INDEX IF NOT EXISTS idx_transaction_status ON "transaction"(status);
	CREATE INDEX IF NOT EXISTS idx_transaction_subaddress ON "transaction"(subaddress);
	CREATE INDEX IF NOT EXISTS idx_transaction_user ON "transaction"(user_id);
	CREATE INDEX IF NOT EXISTS idx_transaction_widget ON "transaction"(widget_id);
	CREATE INDEX IF NOT EXISTS idx_widget_user ON widget(user_id);

	CREATE TABLE IF NOT EXISTS wallet (
		id              TEXT PRIMARY KEY DEFAULT ` + uuidv4 + `,
		user_id         TEXT NOT NULL REFERENCES user(id),
		rpc_url         TEXT,
		rpc_user        TEXT,
		rpc_password    TEXT,
		wallet_file     TEXT,
		wallet_password TEXT,
		created_at      INTEGER NOT NULL,
		updated_at      INTEGER NOT NULL
	);

	CREATE TABLE IF NOT EXISTS api_key (
		id           TEXT PRIMARY KEY DEFAULT ` + uuidv4 + `,
		user_id      TEXT NOT NULL REFERENCES user(id),
		name         TEXT NOT NULL,
		key_hash     TEXT NOT NULL UNIQUE,
		prefix       TEXT NOT NULL,
		created_at   INTEGER NOT NULL,
		expires_at   INTEGER NOT NULL,
		last_used_at INTEGER
	);
	CREATE INDEX IF NOT EXISTS idx_api_key_prefix ON api_key(prefix);
	CREATE INDEX IF NOT EXISTS idx_api_key_user ON api_key(user_id);

	CREATE TABLE IF NOT EXISTS webhook (
		id         TEXT PRIMARY KEY DEFAULT ` + uuidv4 + `,
		user_id    TEXT NOT NULL REFERENCES user(id),
		name       TEXT NOT NULL,
		url        TEXT NOT NULL,
		secret_enc TEXT NOT NULL,
		events     TEXT NOT NULL,
		active     INTEGER NOT NULL DEFAULT 1,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_webhook_user ON webhook(user_id);

	CREATE TABLE IF NOT EXISTS notification_channel (
		id         TEXT PRIMARY KEY DEFAULT ` + uuidv4 + `,
		user_id    TEXT NOT NULL REFERENCES user(id),
		type       TEXT NOT NULL,
		name       TEXT NOT NULL,
		config_enc TEXT NOT NULL,
		events     TEXT NOT NULL,
		active     INTEGER NOT NULL DEFAULT 1,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_channel_user ON notification_channel(user_id);

	CREATE TABLE IF NOT EXISTS notification_delivery (
		id            TEXT PRIMARY KEY DEFAULT ` + uuidv4 + `,
		user_id       TEXT NOT NULL REFERENCES user(id),
		kind          TEXT NOT NULL,
		target_id     TEXT NOT NULL,
		event         TEXT NOT NULL,
		event_id      TEXT NOT NULL,
		payload       TEXT NOT NULL,
		status        TEXT NOT NULL DEFAULT 'pending',
		attempts      INTEGER NOT NULL DEFAULT 0,
		response_code INTEGER NOT NULL DEFAULT 0,
		last_error    TEXT,
		next_retry_at INTEGER NOT NULL,
		created_at    INTEGER NOT NULL,
		delivered_at  INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX IF NOT EXISTS idx_delivery_due ON notification_delivery(status, next_retry_at);
	CREATE INDEX IF NOT EXISTS idx_delivery_target ON notification_delivery(target_id);

	CREATE TABLE IF NOT EXISTS idempotency_key (
		scope          TEXT NOT NULL,
		"key"          TEXT NOT NULL,
		request_hash   TEXT NOT NULL,
		transaction_id TEXT NOT NULL REFERENCES "transaction"(id) ON DELETE CASCADE,
		created_at     INTEGER NOT NULL,
		PRIMARY KEY (scope, "key")
	);
	CREATE INDEX IF NOT EXISTS idx_idempotency_created ON idempotency_key(created_at);
	`

	if _, err := db.conn.Exec(schema); err != nil {
		return err
	}

	return nil
}

func (db *DB) Close() error {
	return db.conn.Close()
}

// sqliteDSN adds per-connection pragmas to the database path. The SQLite
// foreign_keys pragma is not persistent, so it must be set on every connection.
func sqliteDSN(path string) string {
	if path == "" {
		return ""
	}
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	return path + separator + "_foreign_keys=on"
}

// migrate adds columns that CREATE TABLE IF NOT EXISTS cannot add to an
// existing database.
func (db *DB) migrate() error {
	columns := map[string]map[string]string{
		"widget": {
			"confirmations":  "INTEGER",
			"price_fiat":     "REAL NOT NULL DEFAULT 0",
			"price_currency": "TEXT NOT NULL DEFAULT ''",
			"goal_amount":    "REAL NOT NULL DEFAULT 0",
			"goal_currency":  "TEXT NOT NULL DEFAULT 'XMR'",
			"goal_deadline":  "INTEGER NOT NULL DEFAULT 0",
		},
		"transaction": {
			"received_amount":        "INTEGER NOT NULL DEFAULT 0",
			"description":            "TEXT",
			"redirect_url":           "TEXT",
			"callback_url":           "TEXT",
			"metadata":               "TEXT",
			"confirmations_required": "INTEGER",
			"is_test":                "INTEGER NOT NULL DEFAULT 0",
			"reverted_at":            "INTEGER NOT NULL DEFAULT 0",
		},
	}

	// Rename the old status. Underpaid and partial were the same state, and
	// two names for one state confused the API and the UI.
	if _, err := db.conn.Exec(`UPDATE "transaction" SET status = 'partial' WHERE status = 'underpaid'`); err != nil {
		return fmt.Errorf("rename underpaid status: %w", err)
	}
	if _, err := db.conn.Exec(`UPDATE "transaction" SET status = 'expired' WHERE status = 'expired_partial'`); err != nil {
		return fmt.Errorf("merge expired_partial into expired: %w", err)
	}

	for table, wanted := range columns {
		existing, err := db.tableColumns(table)
		if err != nil {
			return err
		}
		for name, definition := range wanted {
			if existing[name] {
				continue
			}
			stmt := fmt.Sprintf(`ALTER TABLE "%s" ADD COLUMN "%s" %s`, table, name, definition)
			if _, err := db.conn.Exec(stmt); err != nil {
				return fmt.Errorf("add %s.%s: %w", table, name, err)
			}
		}
	}

	if err := db.migrateNullableConfirmations(); err != nil {
		return err
	}
	if _, err := db.conn.Exec(`UPDATE "transaction" SET received_amount = amount WHERE status = 'confirmed' AND received_amount = 0 AND amount > 0`); err != nil {
		return fmt.Errorf("backfill received_amount: %w", err)
	}

	return nil
}

func (db *DB) migrateNullableConfirmations() error {
	widgetNotNull, err := db.columnNotNull("widget", "confirmations")
	if err != nil {
		return err
	}
	txNotNull, err := db.columnNotNull("transaction", "confirmations_required")
	if err != nil {
		return err
	}
	if !widgetNotNull && !txNotNull {
		return nil
	}

	ctx := context.Background()
	conn, err := db.conn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("migration connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return fmt.Errorf("disable foreign keys for migration: %w", err)
	}
	committed := false
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return fmt.Errorf("begin migration: %w", err)
	}
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, `ROLLBACK`)
		}
	}()

	if widgetNotNull {
		if err := rebuildWidgetTable(ctx, conn); err != nil {
			return err
		}
	}
	if txNotNull {
		if err := rebuildTransactionTable(ctx, conn); err != nil {
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return fmt.Errorf("commit migration: %w", err)
	}
	committed = true
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`); err != nil {
		return fmt.Errorf("enable foreign keys after migration: %w", err)
	}

	rows, err := conn.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return fmt.Errorf("foreign key check: %w", err)
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		var table, parent string
		var rowid sql.NullInt64
		var fkid int
		_ = rows.Scan(&table, &rowid, &parent, &fkid)
		return fmt.Errorf("foreign key violation after migration: %s row %d -> %s", table, rowid.Int64, parent)
	}
	return rows.Err()
}

func rebuildWidgetTable(ctx context.Context, conn *sql.Conn) error {
	statements := []string{
		`CREATE TABLE widget_new (
	id TEXT PRIMARY KEY DEFAULT (lower(hex(randomblob(4)) || '-' || hex(randomblob(2)) || '-4' || substr(hex(randomblob(2)),2) || '-' || substr('89ab',abs(random())%4+1,1) || substr(hex(randomblob(2)),2) || '-' || hex(randomblob(6)))),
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
	confirmations INTEGER,
	price_fiat REAL NOT NULL DEFAULT 0,
	price_currency TEXT NOT NULL DEFAULT '',
	goal_amount REAL NOT NULL DEFAULT 0,
	goal_currency TEXT NOT NULL DEFAULT 'XMR',
	goal_deadline INTEGER NOT NULL DEFAULT 0
)`,
		`INSERT INTO widget_new (id, user_id, name, mode, theme, show_stats, preset_amounts, button_text,
		custom_message, thank_you_message, primary_color, redirect_url, created_at, updated_at,
		confirmations, price_fiat, price_currency, goal_amount, goal_currency, goal_deadline)
	SELECT id, user_id, name, mode, theme, show_stats, preset_amounts, button_text,
		custom_message, thank_you_message, primary_color, redirect_url, created_at, updated_at,
		CASE WHEN confirmations < 0 THEN NULL ELSE confirmations END,
		price_fiat, price_currency, goal_amount, goal_currency, goal_deadline
	FROM widget`,
		`DROP TABLE widget`,
		`ALTER TABLE widget_new RENAME TO widget`,
		`CREATE INDEX IF NOT EXISTS idx_widget_user ON widget(user_id)`,
	}
	for _, stmt := range statements {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("rebuild widget table: %w", err)
		}
	}
	return nil
}

func rebuildTransactionTable(ctx context.Context, conn *sql.Conn) error {
	statements := []string{
		`CREATE TABLE "transaction_new" (
	id TEXT PRIMARY KEY DEFAULT (lower(hex(randomblob(4)) || '-' || hex(randomblob(2)) || '-4' || substr(hex(randomblob(2)),2) || '-' || substr('89ab',abs(random())%4+1,1) || substr(hex(randomblob(2)),2) || '-' || hex(randomblob(6)))),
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
	confirmations_required INTEGER,
	is_test INTEGER NOT NULL DEFAULT 0,
	reverted_at INTEGER NOT NULL DEFAULT 0
)`,
		`INSERT INTO "transaction_new" (id, user_id, widget_id, subaddress, subaddress_index, amount,
		received_amount, fiat_amount, fiat_currency, status, confirmations, is_payment, donor_name, note,
		tx_hash, created_at, updated_at, confirmed_at, expires_at, description, redirect_url, callback_url,
		metadata, confirmations_required, is_test, reverted_at)
	SELECT id, user_id, widget_id, subaddress, subaddress_index, amount,
		received_amount, fiat_amount, fiat_currency, status, confirmations, is_payment, donor_name, note,
		tx_hash, created_at, updated_at, confirmed_at, expires_at, description, redirect_url, callback_url,
		metadata, CASE WHEN confirmations_required < 0 THEN NULL ELSE confirmations_required END,
		is_test, reverted_at
	FROM "transaction"`,
		`DROP TABLE "transaction"`,
		`ALTER TABLE "transaction_new" RENAME TO "transaction"`,
		`CREATE INDEX IF NOT EXISTS idx_transaction_status ON "transaction"(status)`,
		`CREATE INDEX IF NOT EXISTS idx_transaction_subaddress ON "transaction"(subaddress)`,
		`CREATE INDEX IF NOT EXISTS idx_transaction_user ON "transaction"(user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_transaction_widget ON "transaction"(widget_id)`,
	}
	for _, stmt := range statements {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("rebuild transaction table: %w", err)
		}
	}
	return nil
}

func (db *DB) columnNotNull(table, column string) (bool, error) {
	rows, err := db.conn.Query(fmt.Sprintf(`PRAGMA table_info("%s")`, table))
	if err != nil {
		return false, fmt.Errorf("inspect %s schema: %w", table, err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return false, fmt.Errorf("scan %s schema: %w", table, err)
		}
		if name == column {
			return notNull == 1, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return false, fmt.Errorf("column %s.%s not found", table, column)
}

func (db *DB) tableColumns(table string) (map[string]bool, error) {
	rows, err := db.conn.Query(fmt.Sprintf(`PRAGMA table_info("%s")`, table))
	if err != nil {
		return nil, fmt.Errorf("inspect %s schema: %w", table, err)
	}
	defer func() { _ = rows.Close() }()

	columns := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return nil, fmt.Errorf("scan %s schema: %w", table, err)
		}
		columns[name] = true
	}
	return columns, rows.Err()
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullInt(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func intPtr(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	n := int(v.Int64)
	return &n
}
