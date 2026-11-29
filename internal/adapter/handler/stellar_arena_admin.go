package handler

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/eric/callit-backend/internal/adapter/handler/respond"
	"github.com/eric/callit-backend/internal/adapter/repository"
	"github.com/eric/callit-backend/internal/adapter/stellar"
	"github.com/labstack/echo/v4"
)

var marketIDPattern = regexp.MustCompile(`^[A-Za-z0-9_]{1,32}$`)

// market is the market a request is about: ?market= (for checks and history),
// else the arena's active market.
func (h *StellarArenaHandler) market(c echo.Context) string {
	if m := c.QueryParam("market"); marketIDPattern.MatchString(m) {
		return m
	}
	h.marketMu.RLock()
	active := h.active
	h.marketMu.RUnlock()
	if active != "" {
		return active
	}
	if h.repo != nil {
		if v, err := h.repo.Setting(c.Request().Context(), "active_market"); err == nil && v != "" {
			h.marketMu.Lock()
			h.active = v
			h.marketMu.Unlock()
			return v
		}
	}
	return h.arena.MarketID
}

// admin checks the X-Arena-Admin header against ARENA_ADMIN_TOKEN.
func (h *StellarArenaHandler) admin(c echo.Context) bool {
	want := os.Getenv("ARENA_ADMIN_TOKEN")
	got := c.Request().Header.Get("X-Arena-Admin")
	if len(want) < 16 || subtle.ConstantTimeCompare([]byte(want), []byte(got)) != 1 {
		_ = respond.Err(c, http.StatusUnauthorized, "NOT_ADMIN", "admin token required", nil)
		return false
	}
	return true
}

// Claim pays a winning position out to the visitor's wallet.
func (h *StellarArenaHandler) Claim(c echo.Context) error {
	if !h.ready(c) {
		return nil
	}
	var req struct {
		Token string `json:"token"`
	}
	_ = c.Bind(&req)
	w, err := h.wallet(c, req.Token)
	if err != nil || w == nil {
		return respond.Err(c, http.StatusNotFound, "NO_WALLET", "join the arena first", nil)
	}
	if w.Secret == "" {
		return respond.Err(c, http.StatusBadRequest, "PASSKEY_WALLET", "sign this claim with your passkey", nil)
	}
	mu := h.lock(w.Address)
	if !mu.TryLock() {
		return respond.Err(c, http.StatusConflict, "BUSY", "your last transaction is still confirming", nil)
	}
	defer mu.Unlock()
	ctx, cancel := context.WithTimeout(c.Request().Context(), 60*time.Second)
	defer cancel()
	marketID := h.market(c)
	before, _ := h.arena.USDCBalance(ctx, w.Address)
	hash, err := h.arena.Claim(ctx, &stellar.Wallet{Public: w.Address, Secret: w.Secret}, marketID)
	if err != nil {
		msg := err.Error()
		switch {
		case strings.Contains(msg, "#9"):
			msg = "the market is not resolved yet"
		case strings.Contains(msg, "#11"):
			msg = "you already claimed"
		case strings.Contains(msg, "#12"):
			msg = "no winning position to claim"
		}
		return respond.Err(c, http.StatusBadRequest, "CLAIM_FAILED", msg, nil)
	}
	after, _ := h.arena.USDCBalance(ctx, w.Address)
	h.invalidate()
	return respond.OK(c, map[string]any{"txHash": hash, "txUrl": explorerTx + hash, "payout": math.Round((after-before)*100) / 100, "usdc": after})
}

// Evidence serves the exact report whose SHA-256 is stored on chain.
func (h *StellarArenaHandler) Evidence(c echo.Context) error {
	if !h.ready(c) {
		return nil
	}
	res, err := h.repo.Resolution(c.Request().Context(), h.market(c))
	if err != nil || res == nil {
		return respond.Err(c, http.StatusNotFound, "NOT_RESOLVED", "no evidence report for this market yet", nil)
	}
	c.Response().Header().Set("X-Truth-Digest", res.DigestHex)
	return c.Blob(http.StatusOK, "application/json; charset=utf-8", []byte(res.Report))
}

// AdminResolve settles the active (or given) market with an evidence report.
// The report's SHA-256 goes on chain as the truth digest.
func (h *StellarArenaHandler) AdminResolve(c echo.Context) error {
	if !h.ready(c) || !h.admin(c) {
		return nil
	}
	var req struct {
		Outcome string   `json:"outcome"`
		Summary string   `json:"summary"`
		Sources []string `json:"sources"`
	}
	if err := c.Bind(&req); err != nil {
		return respond.Err(c, http.StatusBadRequest, "BAD_REQUEST", "invalid body", nil)
	}
	outcome := strings.ToLower(req.Outcome)
	if outcome != "yes" && outcome != "no" {
		return respond.Err(c, http.StatusBadRequest, "BAD_OUTCOME", "outcome must be yes or no", nil)
	}
	if strings.TrimSpace(req.Summary) == "" {
		return respond.Err(c, http.StatusBadRequest, "NO_SUMMARY", "summary of the evidence is required", nil)
	}
	ctx, cancel := context.WithTimeout(c.Request().Context(), 90*time.Second)
	defer cancel()
	marketID := h.market(c)
	m, err := h.arena.GetMarketByID(ctx, marketID)
	if err != nil {
		return respond.Err(c, http.StatusBadGateway, "STELLAR_ERROR", err.Error(), nil)
	}
	if m.Status != 0 {
		return respond.Err(c, http.StatusConflict, "ALREADY_RESOLVED", "market is already resolved", nil)
	}
	report := map[string]any{
		"marketId":    marketID,
		"question":    m.Question,
		"outcome":     outcome,
		"summary":     strings.TrimSpace(req.Summary),
		"sources":     req.Sources,
		"poolAtClose": map[string]float64{"yesUsdc": m.YesUSDC, "noUsdc": m.NoUSDC},
		"contract":    stellar.DefaultTestnetConfig().MarketContractID,
		"network":     "testnet",
		"resolvedAt":  time.Now().UTC().Format(time.RFC3339),
	}
	raw, _ := json.MarshalIndent(report, "", "  ")
	digest := sha256.Sum256(raw)
	evidenceURL := "https://callit.my/v1/stellar/arena/evidence?market=" + marketID
	hash, err := h.arena.Resolve(ctx, marketID, outcome == "yes", digest, evidenceURL)
	if err != nil {
		return respond.Err(c, http.StatusBadGateway, "STELLAR_ERROR", "resolve failed: "+err.Error(), nil)
	}
	res := repository.ArenaResolution{MarketID: marketID, OutcomeYes: outcome == "yes", DigestHex: hex.EncodeToString(digest[:]), Report: string(raw), TxHash: hash}
	_ = h.repo.SaveResolution(ctx, res)
	h.invalidate()
	return respond.OK(c, map[string]any{"marketId": marketID, "outcome": outcome, "digest": res.DigestHex, "txUrl": explorerTx + hash, "evidenceUrl": evidenceURL})
}

// AdminMarket creates a new market and makes it the arena's active market.
func (h *StellarArenaHandler) AdminMarket(c echo.Context) error {
	if !h.ready(c) || !h.admin(c) {
		return nil
	}
	var req struct {
		ID       string `json:"id"`
		Question string `json:"question"`
		Hours    int    `json:"hours"`
		FeeBps   uint32 `json:"feeBps"`
		Existing bool   `json:"existing"` // just switch to an existing market
	}
	if err := c.Bind(&req); err != nil || !marketIDPattern.MatchString(req.ID) {
		return respond.Err(c, http.StatusBadRequest, "BAD_ID", "id must be 1-32 letters, digits or _", nil)
	}
	ctx, cancel := context.WithTimeout(c.Request().Context(), 90*time.Second)
	defer cancel()
	out := map[string]any{"marketId": req.ID}
	if !req.Existing {
		if strings.TrimSpace(req.Question) == "" {
			return respond.Err(c, http.StatusBadRequest, "NO_QUESTION", "question is required", nil)
		}
		if req.Hours <= 0 {
			req.Hours = 72
		}
		if req.FeeBps == 0 {
			req.FeeBps = 200
		}
		hash, err := h.arena.CreateMarket(ctx, req.ID, strings.TrimSpace(req.Question), uint64(time.Now().Add(time.Duration(req.Hours)*time.Hour).Unix()), req.FeeBps)
		if err != nil {
			return respond.Err(c, http.StatusBadGateway, "STELLAR_ERROR", err.Error(), nil)
		}
		out["txUrl"] = explorerTx + hash
	} else if _, err := h.arena.GetMarketByID(ctx, req.ID); err != nil {
		return respond.Err(c, http.StatusNotFound, "NO_MARKET", "market not found on chain", nil)
	}
	if err := h.repo.SetSetting(ctx, "active_market", req.ID); err != nil {
		return respond.Err(c, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
	}
	h.marketMu.Lock()
	h.active = req.ID
	h.marketMu.Unlock()
	h.invalidate()
	return respond.OK(c, out)
}
