package database

import (
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestIdempotencyKeyRoundTrip(t *testing.T) {
	db := newTestDB(t)
	user, widget := seedUserAndWidget(t, db)
	tx := seedTransaction(t, db, user.ID)
	now := time.Now().Unix()

	key := &IdempotencyKey{
		Scope:         "user:" + user.ID,
		Key:           "order-1042",
		RequestHash:   "hash-a",
		TransactionID: tx.ID,
		CreatedAt:     now,
	}
	err := db.InTx(func(q Querier) error {
		return InsertIdempotencyKey(q, key)
	})
	if err != nil {
		t.Fatalf("InsertIdempotencyKey: %v", err)
	}

	got, err := GetIdempotencyKey(db, key.Scope, key.Key)
	if err != nil {
		t.Fatalf("GetIdempotencyKey: %v", err)
	}
	if got.TransactionID != tx.ID || got.RequestHash != "hash-a" {
		t.Fatalf("got %+v", got)
	}

	dup := &IdempotencyKey{
		Scope:         key.Scope,
		Key:           key.Key,
		RequestHash:   "hash-b",
		TransactionID: tx.ID,
		CreatedAt:     now,
	}
	err = db.InTx(func(q Querier) error {
		return InsertIdempotencyKey(q, dup)
	})
	if !errors.Is(err, ErrIdempotencyKeyExists) {
		t.Fatalf("duplicate insert error = %v, want ErrIdempotencyKeyExists", err)
	}

	other := &IdempotencyKey{
		Scope:         "widget:" + widget.ID,
		Key:           key.Key,
		RequestHash:   "hash-a",
		TransactionID: tx.ID,
		CreatedAt:     now,
	}
	err = db.InTx(func(q Querier) error {
		return InsertIdempotencyKey(q, other)
	})
	if err != nil {
		t.Fatalf("same key in another scope: %v", err)
	}
}

func TestGetIdempotencyKeyMissing(t *testing.T) {
	db := newTestDB(t)
	_, err := GetIdempotencyKey(db, "user:x", "nope")
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("err = %v, want sql.ErrNoRows", err)
	}
}

func TestPruneIdempotencyKeys(t *testing.T) {
	db := newTestDB(t)
	user, _ := seedUserAndWidget(t, db)
	tx := seedTransaction(t, db, user.ID)
	now := time.Now()

	insert := func(key string, createdAt time.Time) {
		t.Helper()
		err := db.InTx(func(q Querier) error {
			return InsertIdempotencyKey(q, &IdempotencyKey{
				Scope:         "user:" + user.ID,
				Key:           key,
				RequestHash:   "hash",
				TransactionID: tx.ID,
				CreatedAt:     createdAt.Unix(),
			})
		})
		if err != nil {
			t.Fatalf("insert %s: %v", key, err)
		}
	}
	insert("old", now.Add(-IdempotencyKeyTTL-time.Minute))
	insert("fresh", now.Add(-IdempotencyKeyTTL+time.Minute))

	removed, err := db.PruneIdempotencyKeys(now)
	if err != nil {
		t.Fatalf("PruneIdempotencyKeys: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}
	if _, err := GetIdempotencyKey(db, "user:"+user.ID, "old"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old key still present: %v", err)
	}
	if _, err := GetIdempotencyKey(db, "user:"+user.ID, "fresh"); err != nil {
		t.Fatalf("fresh key gone: %v", err)
	}
}

func TestIdempotencyKeyExpiresWithoutPrune(t *testing.T) {
	db := newTestDB(t)
	user, _ := seedUserAndWidget(t, db)
	tx := seedTransaction(t, db, user.ID)
	now := time.Now()

	stale := &IdempotencyKey{
		Scope:         "user:" + user.ID,
		Key:           "reused",
		RequestHash:   "hash-old",
		TransactionID: tx.ID,
		CreatedAt:     now.Add(-IdempotencyKeyTTL - time.Minute).Unix(),
	}
	if err := db.InTx(func(q Querier) error {
		return InsertIdempotencyKey(q, stale)
	}); err != nil {
		t.Fatalf("InsertIdempotencyKey stale: %v", err)
	}
	if _, err := GetIdempotencyKey(db, stale.Scope, stale.Key); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expired key lookup err = %v, want sql.ErrNoRows", err)
	}

	fresh := &IdempotencyKey{
		Scope:         stale.Scope,
		Key:           stale.Key,
		RequestHash:   "hash-new",
		TransactionID: tx.ID,
		CreatedAt:     now.Unix(),
	}
	if err := db.InTx(func(q Querier) error {
		return InsertIdempotencyKey(q, fresh)
	}); err != nil {
		t.Fatalf("InsertIdempotencyKey over expired key: %v", err)
	}
	got, err := GetIdempotencyKey(db, fresh.Scope, fresh.Key)
	if err != nil {
		t.Fatalf("GetIdempotencyKey fresh: %v", err)
	}
	if got.RequestHash != "hash-new" {
		t.Fatalf("request hash = %q, want hash-new", got.RequestHash)
	}
}
