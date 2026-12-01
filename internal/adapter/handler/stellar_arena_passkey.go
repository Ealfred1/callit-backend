package handler

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/eric/callit-backend/internal/adapter/handler/respond"
	"github.com/eric/callit-backend/internal/adapter/repository"
	"github.com/eric/callit-backend/internal/adapter/stellar"
	"github.com/labstack/echo/v4"
)

// Passkey smart wallets. The browser creates a passkey (WebAuthn, P-256);
// Callit deploys a Soroban smart account that only that passkey controls.
// Every bet or claim is signed in the browser with Face ID / Touch ID /
// Windows Hello; Callit only pays the fees.

func b64any(s string) ([]byte, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	s = strings.NewReplacer("+", "-", "/", "_").Replace(s)
	return base64.RawURLEncoding.DecodeString(s)
}

type pendingMeta struct {
	wallet, nickname, action, market string
	yes                      bool
	amount                   float64
}

var passkeyMeta sync.Map // pending id -> pendingMeta

// PasskeyRegister deploys (or finds) the smart wallet for a new passkey.
func (h *StellarArenaHandler) PasskeyRegister(c echo.Context) error {
	if !h.ready(c) {
		return nil
	}
	var req struct {
		CredentialID string `json:"credentialId"`
		PublicKey    string `json:"publicKey"` // base64 SPKI from response.getPublicKey()
		Nickname     string `json:"nickname"`
	}
	if err := c.Bind(&req); err != nil || len(req.CredentialID) < 16 || len(req.CredentialID) > 512 {
		return respond.Err(c, http.StatusBadRequest, "BAD_REQUEST", "missing passkey credential", nil)
	}
	ctx, cancel := context.WithTimeout(c.Request().Context(), 90*time.Second)
	defer cancel()
	if w, err := h.repo.WalletByCredential(ctx, req.CredentialID); err == nil && w != nil {
		return respond.OK(c, map[string]any{"token": w.Token, "address": w.Address, "nickname": w.Nickname, "existing": true})
	}
	spki, err := b64any(req.PublicKey)
	if err != nil {
		return respond.Err(c, http.StatusBadRequest, "BAD_KEY", "public key is not base64", nil)
	}
	pub, err := stellar.PasskeyPublicKey(spki)
	if err != nil {
		return respond.Err(c, http.StatusBadRequest, "BAD_KEY", err.Error(), nil)
	}
	ip := clientIP(c)
	if n, err := h.repo.RecentJoinsFromIP(ctx, ip, 10*time.Minute); err == nil && n >= 80 {
		return respond.Err(c, http.StatusTooManyRequests, "SLOW_DOWN", "too many new wallets from this network; try again in a few minutes", nil)
	}
	addr, deployTx, fundTx, err := h.arena.DeployPasskeyWallet(ctx, pub, 10)
	if err != nil {
		return respond.Err(c, http.StatusBadGateway, "STELLAR_ERROR", "could not create your passkey wallet: "+err.Error(), nil)
	}
	aw := repository.ArenaWallet{Token: newToken(), Address: addr, Nickname: cleanNickname(req.Nickname, addr), FundingTx: fundTx}
	if err := h.repo.SavePasskeyWallet(ctx, aw, req.CredentialID, hex.EncodeToString(pub), ip); err != nil {
		return respond.Err(c, http.StatusInternalServerError, "DB_ERROR", "wallet created but not saved", nil)
	}
	h.invalidate()
	out := map[string]any{"token": aw.Token, "address": addr, "nickname": aw.Nickname, "usdc": 10.0,
		"fundingTx": fundTx, "fundingTxUrl": explorerTx + fundTx}
	if deployTx != "" {
		out["deployTxUrl"] = explorerTx + deployTx
	}
	return respond.OK(c, out)
}

// PasskeyLogin returns the session for a passkey the browser just used.
func (h *StellarArenaHandler) PasskeyLogin(c echo.Context) error {
	if !h.ready(c) {
		return nil
	}
	var req struct {
		CredentialID string `json:"credentialId"`
	}
	_ = c.Bind(&req)
	w, err := h.repo.WalletByCredential(c.Request().Context(), req.CredentialID)
	if err != nil || w == nil {
		return respond.Err(c, http.StatusNotFound, "NO_WALLET", "no wallet for this passkey yet", nil)
	}
	return respond.OK(c, map[string]any{"token": w.Token, "address": w.Address, "nickname": w.Nickname})
}

// PasskeyPrepare builds a bet or claim and returns the challenge to sign.
func (h *StellarArenaHandler) PasskeyPrepare(c echo.Context) error {
	if !h.ready(c) {
		return nil
	}
	var req struct {
		Token  string  `json:"token"`
		Action string  `json:"action"` // bet | claim
		Side   string  `json:"side"`
		Amount float64 `json:"amount"`
	}
	if err := c.Bind(&req); err != nil {
		return respond.Err(c, http.StatusBadRequest, "BAD_REQUEST", "invalid request", nil)
	}
	w, err := h.wallet(c, req.Token)
	if err != nil || w == nil || !strings.HasPrefix(w.Address, "C") {
		return respond.Err(c, http.StatusNotFound, "NO_WALLET", "create a passkey wallet first", nil)
	}
	ctx, cancel := context.WithTimeout(c.Request().Context(), 45*time.Second)
	defer cancel()
	marketID := h.market(c)
	meta := pendingMeta{wallet: w.Address, nickname: w.Nickname, action: req.Action, market: marketID}
	var call *stellar.PendingPasskeyCall
	switch req.Action {
	case "bet":
		side := strings.ToLower(req.Side)
		if side != "yes" && side != "no" {
			return respond.Err(c, http.StatusBadRequest, "BAD_SIDE", "side must be yes or no", nil)
		}
		if req.Amount <= 0 || req.Amount > 10 || math.Round(req.Amount*100) != req.Amount*100 {
			return respond.Err(c, http.StatusBadRequest, "BAD_AMOUNT", "amount must be between 0.01 and 10 USDC", nil)
		}
		if bal, err := h.arena.USDCBalance(ctx, w.Address); err == nil && bal+1e-9 < req.Amount {
			return respond.Err(c, http.StatusBadRequest, "LOW_BALANCE", fmt.Sprintf("you have %.2f USDC; top up first", bal), nil)
		}
		meta.yes, meta.amount = side == "yes", req.Amount
		call, err = h.arena.PreparePasskeyBet(ctx, w.Address, marketID, meta.yes, req.Amount)
	case "claim":
		call, err = h.arena.PreparePasskeyClaim(ctx, w.Address, marketID)
	default:
		return respond.Err(c, http.StatusBadRequest, "BAD_ACTION", "action must be bet or claim", nil)
	}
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
		return respond.Err(c, http.StatusBadGateway, "STELLAR_ERROR", msg, nil)
	}
	passkeyMeta.Store(call.ID, meta)
	return respond.OK(c, map[string]any{"id": call.ID, "challenge": call.ChallengeB64()})
}

// PasskeySubmit takes the WebAuthn assertion and submits the transaction.
func (h *StellarArenaHandler) PasskeySubmit(c echo.Context) error {
	if !h.ready(c) {
		return nil
	}
	var req struct {
		Token             string `json:"token"`
		ID                string `json:"id"`
		AuthenticatorData string `json:"authenticatorData"`
		ClientDataJSON    string `json:"clientDataJSON"`
		Signature         string `json:"signature"`
	}
	if err := c.Bind(&req); err != nil {
		return respond.Err(c, http.StatusBadRequest, "BAD_REQUEST", "invalid request", nil)
	}
	w, err := h.wallet(c, req.Token)
	if err != nil || w == nil {
		return respond.Err(c, http.StatusNotFound, "NO_WALLET", "create a passkey wallet first", nil)
	}
	ad, err1 := b64any(req.AuthenticatorData)
	cd, err2 := b64any(req.ClientDataJSON)
	sig, err3 := b64any(req.Signature)
	if err1 != nil || err2 != nil || err3 != nil {
		return respond.Err(c, http.StatusBadRequest, "BAD_ASSERTION", "passkey response is not base64", nil)
	}
	mu := h.lock(w.Address)
	if !mu.TryLock() {
		return respond.Err(c, http.StatusConflict, "BUSY", "your last transaction is still confirming", nil)
	}
	defer mu.Unlock()
	ctx, cancel := context.WithTimeout(c.Request().Context(), 60*time.Second)
	defer cancel()
	before, _ := h.arena.USDCBalance(ctx, w.Address)
	hash, err := h.arena.SubmitPasskey(ctx, req.ID, w.Address, ad, cd, sig)
	if err != nil {
		return respond.Err(c, http.StatusBadGateway, "STELLAR_ERROR", "transaction did not go through: "+err.Error(), nil)
	}
	after, _ := h.arena.USDCBalance(ctx, w.Address)
	out := map[string]any{"txHash": hash, "txUrl": explorerTx + hash, "usdc": after}
	if v, ok := passkeyMeta.LoadAndDelete(req.ID); ok {
		m := v.(pendingMeta)
		if m.action == "bet" {
			_ = h.repo.SaveBet(ctx, repository.ArenaBet{MarketID: m.market, Address: w.Address, Nickname: w.Nickname, Yes: m.yes, USDC: m.amount, TxHash: hash})
			out["side"], out["amount"] = map[bool]string{true: "yes", false: "no"}[m.yes], m.amount
		} else {
			out["payout"] = math.Round((after-before)*100) / 100
		}
	}
	h.invalidate()
	return respond.OK(c, out)
}
