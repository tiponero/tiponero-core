package handlers

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tiponero/tiponero-core/internal/auth"
	"github.com/tiponero/tiponero-core/internal/crypto"
	"github.com/tiponero/tiponero-core/internal/database"
)

func webhookJSON(hook *database.Webhook) map[string]any {
	return map[string]any{
		"id":         hook.ID,
		"name":       hook.Name,
		"url":        hook.URL,
		"events":     database.SplitEvents(hook.Events),
		"active":     hook.Active,
		"created_at": hook.CreatedAt,
		"updated_at": hook.UpdatedAt,
	}
}

type deliveryJSON struct {
	ID           string          `json:"id"`
	Kind         string          `json:"kind"`
	TargetID     string          `json:"target_id"`
	Event        string          `json:"event"`
	EventID      string          `json:"event_id"`
	Status       string          `json:"status"`
	Attempts     int             `json:"attempts"`
	ResponseCode int             `json:"response_code"`
	LastError    string          `json:"last_error,omitempty"`
	NextRetryAt  int64           `json:"next_retry_at"`
	CreatedAt    int64           `json:"created_at"`
	DeliveredAt  int64           `json:"delivered_at"`
	Payload      json.RawMessage `json:"payload,omitempty"`
}

func toDeliveryJSON(d *database.NotificationDelivery) deliveryJSON {
	out := deliveryJSON{
		ID:           d.ID,
		Kind:         string(d.Kind),
		TargetID:     d.TargetID,
		Event:        d.Event,
		EventID:      d.EventID,
		Status:       string(d.Status),
		Attempts:     d.Attempts,
		ResponseCode: d.ResponseCode,
		LastError:    d.LastError,
		NextRetryAt:  d.NextRetryAt,
		CreatedAt:    d.CreatedAt,
		DeliveredAt:  d.DeliveredAt,
	}
	if d.Payload != "" && json.Valid([]byte(d.Payload)) {
		out.Payload = json.RawMessage(d.Payload)
	}
	return out
}

func (h *APIHandler) ListWebhooks(w http.ResponseWriter, r *http.Request) {
	userID := auth.UserIDFromContext(r.Context())

	hooks, err := h.db.ListWebhooks(userID)
	if err != nil {
		h.log.Error().Err(err).Msg("api: failed to list webhooks")
		apiError(w, http.StatusInternalServerError, "failed to list webhooks")
		return
	}

	out := make([]map[string]any, 0, len(hooks))
	for i := range hooks {
		out = append(out, webhookJSON(&hooks[i]))
	}

	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (h *APIHandler) GetWebhook(w http.ResponseWriter, r *http.Request) {
	userID := auth.UserIDFromContext(r.Context())

	hook, err := h.db.GetWebhook(chi.URLParam(r, "id"), userID)
	if err != nil {
		apiError(w, http.StatusNotFound, "webhook not found")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"data": webhookJSON(hook)})
}

func (h *APIHandler) CreateWebhook(w http.ResponseWriter, r *http.Request) {
	userID := auth.UserIDFromContext(r.Context())

	var body struct {
		Name   string   `json:"name"`
		URL    string   `json:"url"`
		Events []string `json:"events"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apiError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	if strings.TrimSpace(body.Name) == "" {
		apiError(w, http.StatusBadRequest, "name is required")
		return
	}
	if err := validateEndpointURL(body.URL); err != nil {
		apiError(w, http.StatusBadRequest, "url is not valid: "+err.Error())
		return
	}

	events := body.Events
	if len(events) == 0 {
		events = database.AllEvents
	}
	for _, e := range events {
		if !knownEvent(e) {
			apiError(w, http.StatusBadRequest, "unknown event: "+e)
			return
		}
	}

	secret := randomToken()
	secretEnc, err := crypto.Encrypt(h.notifyEncKey, secret)
	if err != nil {
		h.log.Error().Err(err).Msg("api: failed to encrypt webhook secret")
		apiError(w, http.StatusInternalServerError, "failed to create webhook")
		return
	}

	now := time.Now().Unix()
	hook := &database.Webhook{
		UserID:    userID,
		Name:      strings.TrimSpace(body.Name),
		URL:       body.URL,
		SecretEnc: secretEnc,
		Events:    database.JoinEvents(events),
		Active:    true,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := h.db.CreateWebhook(hook); err != nil {
		h.log.Error().Err(err).Msg("api: failed to create webhook")
		apiError(w, http.StatusInternalServerError, "failed to create webhook")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{"data": map[string]any{
		"id":     hook.ID,
		"name":   hook.Name,
		"url":    hook.URL,
		"events": database.SplitEvents(hook.Events),
		"secret": secret,
		"note":   "Store this secret now. It is not shown again.",
	}})
}

// UpdateWebhook changes the name, URL, event list, or active flag. Fields that
// the body omits stay as they are.
func (h *APIHandler) UpdateWebhook(w http.ResponseWriter, r *http.Request) {
	userID := auth.UserIDFromContext(r.Context())

	hook, err := h.db.GetWebhook(chi.URLParam(r, "id"), userID)
	if err != nil {
		apiError(w, http.StatusNotFound, "webhook not found")
		return
	}

	var body struct {
		Name   *string  `json:"name"`
		URL    *string  `json:"url"`
		Events []string `json:"events"`
		Active *bool    `json:"active"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apiError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	if body.Name != nil {
		name := strings.TrimSpace(*body.Name)
		if name == "" {
			apiError(w, http.StatusBadRequest, "name must not be empty")
			return
		}
		hook.Name = name
	}
	if body.URL != nil {
		if err := validateEndpointURL(*body.URL); err != nil {
			apiError(w, http.StatusBadRequest, "url is not valid: "+err.Error())
			return
		}
		hook.URL = *body.URL
	}
	if body.Events != nil {
		if len(body.Events) == 0 {
			apiError(w, http.StatusBadRequest, "events must not be empty")
			return
		}
		for _, e := range body.Events {
			if !knownEvent(e) {
				apiError(w, http.StatusBadRequest, "unknown event: "+e)
				return
			}
		}
		hook.Events = database.JoinEvents(body.Events)
	}
	if body.Active != nil {
		hook.Active = *body.Active
	}

	if err := h.db.UpdateWebhook(hook); err != nil {
		h.log.Error().Err(err).Msg("api: failed to update webhook")
		apiError(w, http.StatusInternalServerError, "failed to update webhook")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"data": webhookJSON(hook)})
}

func (h *APIHandler) DeleteWebhook(w http.ResponseWriter, r *http.Request) {
	userID := auth.UserIDFromContext(r.Context())
	id := chi.URLParam(r, "id")

	if _, err := h.db.GetWebhook(id, userID); err != nil {
		apiError(w, http.StatusNotFound, "webhook not found")
		return
	}
	if err := h.db.DeleteWebhook(id, userID); err != nil {
		h.log.Error().Err(err).Msg("api: failed to delete webhook")
		apiError(w, http.StatusInternalServerError, "failed to delete webhook")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"deleted": id})
}

func (h *APIHandler) RotateWebhookSecret(w http.ResponseWriter, r *http.Request) {
	userID := auth.UserIDFromContext(r.Context())

	hook, err := h.db.GetWebhook(chi.URLParam(r, "id"), userID)
	if err != nil {
		apiError(w, http.StatusNotFound, "webhook not found")
		return
	}

	secret := randomToken()
	secretEnc, err := crypto.Encrypt(h.notifyEncKey, secret)
	if err != nil {
		h.log.Error().Err(err).Msg("api: failed to encrypt webhook secret")
		apiError(w, http.StatusInternalServerError, "failed to rotate secret")
		return
	}
	if err := h.db.UpdateWebhookSecret(hook.ID, userID, secretEnc); err != nil {
		h.log.Error().Err(err).Msg("api: failed to rotate webhook secret")
		apiError(w, http.StatusInternalServerError, "failed to rotate secret")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"id":     hook.ID,
		"secret": secret,
		"note":   "Store this secret now. It is not shown again. The old secret stops working immediately.",
	}})
}

func (h *APIHandler) TestWebhook(w http.ResponseWriter, r *http.Request) {
	userID := auth.UserIDFromContext(r.Context())

	hook, err := h.db.GetWebhook(chi.URLParam(r, "id"), userID)
	if err != nil {
		apiError(w, http.StatusNotFound, "webhook not found")
		return
	}

	delivery, err := enqueueTestEvent(h.db, h.hostURL, h.requiredConfirmations, userID, database.DeliveryKindWebhook, hook.ID)
	if err != nil {
		h.log.Error().Err(err).Msg("api: failed to queue test delivery")
		apiError(w, http.StatusInternalServerError, "failed to queue test delivery")
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]any{"data": map[string]any{
		"delivery_id": delivery.ID,
		"event":       delivery.Event,
	}})
}

func validDeliveryStatus(status database.DeliveryStatus) bool {
	switch status {
	case "", database.DeliveryPending, database.DeliveryDelivered, database.DeliveryFailed:
		return true
	default:
		return false
	}
}

// ListDeliveries returns the notification delivery log, newest first. Filters:
// status, kind, target_id, event. Pages: page, limit (max 100).
func (h *APIHandler) ListDeliveries(w http.ResponseWriter, r *http.Request) {
	userID := auth.UserIDFromContext(r.Context())
	query := r.URL.Query()

	page, _ := strconv.Atoi(query.Get("page"))
	if page < 1 {
		page = 1
	}
	limit, _ := strconv.Atoi(query.Get("limit"))
	if limit < 1 || limit > 100 {
		limit = 20
	}

	status := database.DeliveryStatus(query.Get("status"))
	if !validDeliveryStatus(status) {
		apiError(w, http.StatusBadRequest, "status must be pending, delivered, or failed")
		return
	}
	kind := database.DeliveryKind(query.Get("kind"))
	if kind != "" && kind != database.DeliveryKindWebhook && kind != database.DeliveryKindChannel {
		apiError(w, http.StatusBadRequest, "kind must be webhook or channel")
		return
	}

	filter := database.DeliveryFilter{
		Status:   status,
		Kind:     kind,
		TargetID: query.Get("target_id"),
		Event:    query.Get("event"),
	}

	total, err := h.db.CountDeliveries(userID, filter)
	if err != nil {
		h.log.Error().Err(err).Msg("api: failed to count deliveries")
		apiError(w, http.StatusInternalServerError, "failed to list deliveries")
		return
	}

	filter.Skip = (page - 1) * limit
	filter.Take = limit
	rows, err := h.db.ListDeliveriesFiltered(userID, filter)
	if err != nil {
		h.log.Error().Err(err).Msg("api: failed to list deliveries")
		apiError(w, http.StatusInternalServerError, "failed to list deliveries")
		return
	}

	out := make([]deliveryJSON, len(rows))
	for i := range rows {
		out[i] = toDeliveryJSON(&rows[i])
	}

	totalPages := (total + limit - 1) / limit
	writeJSON(w, http.StatusOK, map[string]any{
		"data": out,
		"pagination": paginationJSON{
			Page:       page,
			Limit:      limit,
			Total:      total,
			TotalPages: totalPages,
		},
	})
}

// RetryDelivery requeues a failed delivery with a fresh attempt budget.
func (h *APIHandler) RetryDelivery(w http.ResponseWriter, r *http.Request) {
	userID := auth.UserIDFromContext(r.Context())
	id := chi.URLParam(r, "id")

	delivery, err := h.db.GetDelivery(id, userID)
	if err != nil {
		apiError(w, http.StatusNotFound, "delivery not found")
		return
	}
	if delivery.Status != database.DeliveryFailed {
		apiError(w, http.StatusConflict, "only failed deliveries can be retried")
		return
	}

	ok, err := h.db.RetryDelivery(id, userID, time.Now().Unix())
	if err != nil {
		h.log.Error().Err(err).Msg("api: failed to retry delivery")
		apiError(w, http.StatusInternalServerError, "failed to retry delivery")
		return
	}
	if !ok {
		apiError(w, http.StatusConflict, "the delivery changed state; retry again")
		return
	}

	updated, err := h.db.GetDelivery(id, userID)
	if err != nil {
		h.log.Error().Err(err).Msg("api: failed to reload delivery")
		apiError(w, http.StatusInternalServerError, "failed to retry delivery")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"data": toDeliveryJSON(updated)})
}

func knownEvent(event string) bool {
	for _, e := range database.AllEvents {
		if e == event {
			return true
		}
	}
	return false
}
