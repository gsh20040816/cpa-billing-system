package cpa

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gsh20040816/cpa-billing-system/internal/config"
)

func TestSyncModelPricesIncludesErrorDetail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v0/management/model-prices/sync" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"upstream timeout"}`))
	}))
	defer srv.Close()

	c := NewCPAMPClient(&config.Settings{
		CPAMPBaseURL:  srv.URL,
		CPAMPAdminKey: "test-key",
	})
	_, err := c.SyncModelPrices([]string{"gpt-5.4"})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "HTTP 500") || !strings.Contains(err.Error(), "upstream timeout") {
		t.Fatalf("unexpected error message: %v", err)
	}
}
