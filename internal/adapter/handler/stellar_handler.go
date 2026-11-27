package handler

import (
	"net/http"

	"github.com/eric/callit-backend/internal/adapter/handler/respond"
	"github.com/eric/callit-backend/internal/adapter/stellar"
	"github.com/labstack/echo/v4"
)

type StellarHandler struct {
	client *stellar.Client
}

func NewStellarHandler(client *stellar.Client) *StellarHandler {
	return &StellarHandler{client: client}
}

// Config returns the contract addresses and network details for Stellar Testnet.
func (h *StellarHandler) Config(c echo.Context) error {
	return respond.OK(c, h.client.GetConfig())
}

// Faucet funds a testnet address using Stellar Friendbot for live demo betting.
func (h *StellarHandler) Faucet(c echo.Context) error {
	var req struct {
		Address string `json:"address"`
	}
	if err := c.Bind(&req); err != nil || req.Address == "" {
		return respond.Err(c, http.StatusBadRequest, "INVALID_ADDRESS", "stellar address is required", nil)
	}

	if err := h.client.FundTestnetAccount(c.Request().Context(), req.Address); err != nil {
		return respond.Err(c, http.StatusInternalServerError, "FAUCET_ERROR", err.Error(), nil)
	}

	return respond.OK(c, map[string]any{
		"address": req.Address,
		"funded":  true,
		"network": "testnet",
		"message": "account funded successfully via friendbot",
	})
}

// Health checks the status of Soroban RPC.
func (h *StellarHandler) Health(c echo.Context) error {
	res, err := h.client.GetHealth(c.Request().Context())
	if err != nil {
		return respond.Err(c, http.StatusBadGateway, "STELLAR_RPC_DOWN", err.Error(), nil)
	}
	return respond.OK(c, res)
}
