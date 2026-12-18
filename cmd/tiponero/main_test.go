package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tiponero/tiponero-core/internal/monero"
)

func TestRetryOpenWalletSucceedsAfterRPCRecovers(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n < 3 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      "0",
				"error":   map[string]any{"code": -1, "message": "not ready"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": "0", "result": map[string]any{}})
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := monero.NewClient(srv.URL, "", "")
	retryOpenWallet(ctx, client, "wallet", "pass", 5*time.Millisecond)

	if got := calls.Load(); got != 3 {
		t.Fatalf("open_wallet calls = %d, want 3", got)
	}
}
