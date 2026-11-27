package handler_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eric/callit-backend/internal/adapter/handler"
	"github.com/eric/callit-backend/internal/adapter/stellar"
	"github.com/labstack/echo/v4"
)

func TestStellarHandler_Config(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/v1/stellar/config", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	client := stellar.NewClient(stellar.DefaultTestnetConfig())
	h := handler.NewStellarHandler(client)

	if err := h.Config(c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}

	data, ok := res["data"].(map[string]any)
	if !ok {
		t.Fatalf("missing data in response: %v", res)
	}

	if data["network"] != "testnet" {
		t.Fatalf("expected network testnet, got %v", data["network"])
	}
	if data["marketContractId"] != "CAQG6UE4TJ2HLV6BRMMA5AF3J6ITPUTIGE4YE65YX72C4NRGIOSVXPLR" {
		t.Fatalf("unexpected market contract id: %v", data["marketContractId"])
	}
}
