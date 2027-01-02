package database

import (
	"testing"
	"time"
)

func enqueueTestDelivery(t *testing.T, db *DB, userID string, d *NotificationDelivery) *NotificationDelivery {
	t.Helper()
	if d.UserID == "" {
		d.UserID = userID
	}
	if d.Kind == "" {
		d.Kind = DeliveryKindWebhook
	}
	if d.Status == "" {
		d.Status = DeliveryPending
	}
	if d.Event == "" {
		d.Event = EventPaymentConfirmed
	}
	if d.EventID == "" {
		d.EventID = "evt-1"
	}
	if d.Payload == "" {
		d.Payload = `{}`
	}
	if d.CreatedAt == 0 {
		d.CreatedAt = time.Now().Unix()
	}
	if d.NextRetryAt == 0 {
		d.NextRetryAt = time.Now().Unix()
	}
	if err := EnqueueDelivery(db, d); err != nil {
		t.Fatalf("EnqueueDelivery: %v", err)
	}
	return d
}

func TestDeliveryFilterAndCount(t *testing.T) {
	db := newTestDB(t)
	user, _ := seedUserAndWidget(t, db)

	pending := enqueueTestDelivery(t, db, user.ID, &NotificationDelivery{TargetID: "hook-1"})
	failed := enqueueTestDelivery(t, db, user.ID, &NotificationDelivery{TargetID: "hook-1", Status: DeliveryFailed})
	enqueueTestDelivery(t, db, user.ID, &NotificationDelivery{Kind: DeliveryKindChannel, TargetID: "chan-1", Event: EventPaymentExpired})

	all, err := db.ListDeliveriesFiltered(user.ID, DeliveryFilter{})
	if err != nil {
		t.Fatalf("ListDeliveriesFiltered: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("all = %d, want 3", len(all))
	}

	onlyFailed, err := db.ListDeliveriesFiltered(user.ID, DeliveryFilter{Status: DeliveryFailed})
	if err != nil {
		t.Fatalf("filter status: %v", err)
	}
	if len(onlyFailed) != 1 || onlyFailed[0].ID != failed.ID {
		t.Fatalf("filter status returned %+v", onlyFailed)
	}

	byTarget, err := db.ListDeliveriesFiltered(user.ID, DeliveryFilter{TargetID: "hook-1"})
	if err != nil {
		t.Fatalf("filter target: %v", err)
	}
	if len(byTarget) != 2 {
		t.Fatalf("filter target = %d, want 2", len(byTarget))
	}

	channels, err := db.ListDeliveriesFiltered(user.ID, DeliveryFilter{Kind: DeliveryKindChannel})
	if err != nil {
		t.Fatalf("filter kind: %v", err)
	}
	if len(channels) != 1 {
		t.Fatalf("filter kind = %d, want 1", len(channels))
	}

	count, err := db.CountDeliveries(user.ID, DeliveryFilter{TargetID: "hook-1"})
	if err != nil {
		t.Fatalf("CountDeliveries: %v", err)
	}
	if count != 2 {
		t.Fatalf("count = %d, want 2", count)
	}

	got, err := db.GetDelivery(pending.ID, user.ID)
	if err != nil {
		t.Fatalf("GetDelivery: %v", err)
	}
	if got.ID != pending.ID {
		t.Fatalf("GetDelivery returned %q", got.ID)
	}
}

func TestRetryDeliveryRequeuesOnlyFailed(t *testing.T) {
	db := newTestDB(t)
	user, _ := seedUserAndWidget(t, db)

	failed := enqueueTestDelivery(t, db, user.ID, &NotificationDelivery{
		TargetID: "hook-1", Status: DeliveryFailed, Attempts: 6, ResponseCode: 500, LastError: "endpoint returned status 500",
	})
	pending := enqueueTestDelivery(t, db, user.ID, &NotificationDelivery{TargetID: "hook-1"})
	now := time.Now().Unix()

	ok, err := db.RetryDelivery(failed.ID, user.ID, now)
	if err != nil || !ok {
		t.Fatalf("RetryDelivery failed row = %v, %v", ok, err)
	}
	got, err := db.GetDelivery(failed.ID, user.ID)
	if err != nil {
		t.Fatalf("GetDelivery: %v", err)
	}
	if got.Status != DeliveryPending || got.Attempts != 0 || got.ResponseCode != 0 || got.LastError != "" {
		t.Fatalf("retried delivery = %+v", got)
	}

	ok, err = db.RetryDelivery(pending.ID, user.ID, now)
	if err != nil {
		t.Fatalf("RetryDelivery pending: %v", err)
	}
	if ok {
		t.Fatal("RetryDelivery requeued a pending delivery")
	}

	ok, err = db.RetryDelivery("missing", user.ID, now)
	if err != nil {
		t.Fatalf("RetryDelivery missing: %v", err)
	}
	if ok {
		t.Fatal("RetryDelivery reported a missing row")
	}
}

func TestDeleteWebhookCancelsPendingDeliveries(t *testing.T) {
	db := newTestDB(t)
	user, _ := seedUserAndWidget(t, db)
	now := time.Now().Unix()

	hook := &Webhook{
		UserID: user.ID, Name: "hook", URL: "https://example.test/hook", SecretEnc: "x",
		Events: JoinEvents(AllEvents), Active: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := db.CreateWebhook(hook); err != nil {
		t.Fatalf("CreateWebhook: %v", err)
	}
	pending := enqueueTestDelivery(t, db, user.ID, &NotificationDelivery{TargetID: hook.ID})
	delivered := enqueueTestDelivery(t, db, user.ID, &NotificationDelivery{TargetID: hook.ID, Status: DeliveryDelivered})

	if err := db.DeleteWebhook(hook.ID, user.ID); err != nil {
		t.Fatalf("DeleteWebhook: %v", err)
	}

	gotPending, err := db.GetDelivery(pending.ID, user.ID)
	if err != nil {
		t.Fatalf("GetDelivery pending: %v", err)
	}
	if gotPending.Status != DeliveryFailed || gotPending.LastError != "webhook deleted" {
		t.Fatalf("pending delivery = %+v", gotPending)
	}
	gotDelivered, err := db.GetDelivery(delivered.ID, user.ID)
	if err != nil {
		t.Fatalf("GetDelivery delivered: %v", err)
	}
	if gotDelivered.Status != DeliveryDelivered {
		t.Fatalf("delivered row changed: %+v", gotDelivered)
	}
}
