package handler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/eric/callit-backend/internal/adapter/handler/respond"
	"github.com/eric/callit-backend/internal/adapter/repository"
	"github.com/eric/callit-backend/internal/adapter/stellar"
	"github.com/labstack/echo/v4"
)

const explorerTx = "https://stellar.expert/explorer/testnet/tx/"

// StellarArenaHandler serves the live showcase: real testnet wallets and
// real bets on the Callit market contract, with fees paid by Callit.
type StellarArenaHandler struct {
	arena *stellar.Arena
	repo  *repository.ArenaRepository

	locks sync.Map // address -> *sync.Mutex, one transaction at a time per wallet
	topup sync.Map // address -> time.Time of last top-up

	stateMu  sync.Mutex
	stateAt  time.Time
	stateVal map[string]any

	marketMu sync.RWMutex
	active   string // market the arena is currently showing
}

func NewStellarArenaHandler(arena *stellar.Arena, repo *repository.ArenaRepository) *StellarArenaHandler {
	return &StellarArenaHandler{arena: arena, repo: repo}
}

func (h *StellarArenaHandler) ready(c echo.Context) bool {
	if h.arena == nil || h.repo == nil {
		_ = respond.Err(c, http.StatusServiceUnavailable, "ARENA_OFF", "the live arena is not configured on this server", nil)
		return false
	}
	return true
}

func clientIP(c echo.Context) string {
	if xf := c.Request().Header.Get("X-Forwarded-For"); xf != "" {
		return strings.TrimSpace(strings.Split(xf, ",")[0])
	}
	return c.RealIP()
}

func cleanNickname(s, address string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ' || r == '_' || r == '-' || r == '.' {
			b.WriteRune(r)
		}
		if b.Len() >= 20 {
			break
		}
	}
	if n := strings.TrimSpace(b.String()); n != "" {
		return n
	}
	return "Player " + address[len(address)-4:]
}

func newToken() string {
	buf := make([]byte, 24)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func (h *StellarArenaHandler) lock(addr string) *sync.Mutex {
	m, _ := h.locks.LoadOrStore(addr, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// Join creates a funded testnet wallet for the visitor.
func (h *StellarArenaHandler) Join(c echo.Context) error {
	if !h.ready(c) {
		return nil
	}
	var req struct {
		Nickname string `json:"nickname"`
	}
	_ = c.Bind(&req)
	ctx, cancel := context.WithTimeout(c.Request().Context(), 90*time.Second)
	defer cancel()

	ip := clientIP(c)
	if n, err := h.repo.RecentJoinsFromIP(ctx, ip, 10*time.Minute); err == nil && n >= 80 {
		return respond.Err(c, http.StatusTooManyRequests, "SLOW_DOWN", "too many new wallets from this network; try again in a few minutes", nil)
	}
	w, err := h.arena.NewWallet(ctx)
	if err != nil {
		return respond.Err(c, http.StatusBadGateway, "STELLAR_ERROR", "could not create your testnet wallet: "+err.Error(), nil)
	}
	aw := repository.ArenaWallet{Token: newToken(), Address: w.Public, Secret: w.Secret, Nickname: cleanNickname(req.Nickname, w.Public), FundingTx: w.TxHash}
	if err := h.repo.SaveWallet(ctx, aw, ip); err != nil {
		return respond.Err(c, http.StatusInternalServerError, "DB_ERROR", "wallet created but not saved", nil)
	}
	h.invalidate()
	return respond.OK(c, map[string]any{
		"token": aw.Token, "address": aw.Address, "nickname": aw.Nickname,
		"usdc": 10.0, "fundingTx": w.TxHash, "fundingTxUrl": explorerTx + w.TxHash,
	})
}

func (h *StellarArenaHandler) wallet(c echo.Context, token string) (*repository.ArenaWallet, error) {
	if len(token) < 20 {
		return nil, nil
	}
	return h.repo.WalletByToken(c.Request().Context(), token)
}

// Me returns the visitor's address and live USDC balance.
func (h *StellarArenaHandler) Me(c echo.Context) error {
	if !h.ready(c) {
		return nil
	}
	w, err := h.wallet(c, c.QueryParam("token"))
	if err != nil || w == nil {
		return respond.Err(c, http.StatusNotFound, "NO_WALLET", "join the arena first", nil)
	}
	bal, err := h.arena.USDCBalance(c.Request().Context(), w.Address)
	if err != nil {
		return respond.Err(c, http.StatusBadGateway, "STELLAR_ERROR", err.Error(), nil)
	}
	out := map[string]any{"address": w.Address, "nickname": w.Nickname, "usdc": bal, "marketId": h.market(c)}
	if pos, err := h.arena.GetPosition(c.Request().Context(), h.market(c), w.Address); err == nil {
		out["position"] = pos
		if m, err := h.arena.GetMarketByID(c.Request().Context(), h.market(c)); err == nil && m.Status == 1 && !pos.Claimed {
			out["claimable"] = (m.WinningYes && pos.YesUSDC > 0) || (!m.WinningYes && pos.NoUSDC > 0)
		}
	}
	return respond.OK(c, out)
}

// Bet places a real YES/NO bet on the showcase market.
func (h *StellarArenaHandler) Bet(c echo.Context) error {
	if !h.ready(c) {
		return nil
	}
	var req struct {
		Token  string  `json:"token"`
		Side   string  `json:"side"`
		Amount float64 `json:"amount"`
	}
	if err := c.Bind(&req); err != nil {
		return respond.Err(c, http.StatusBadRequest, "BAD_REQUEST", "invalid bet", nil)
	}
	side := strings.ToLower(req.Side)
	if side != "yes" && side != "no" {
		return respond.Err(c, http.StatusBadRequest, "BAD_SIDE", "side must be yes or no", nil)
	}
	if req.Amount <= 0 || req.Amount > 10 || math.Round(req.Amount*100) != req.Amount*100 {
		return respond.Err(c, http.StatusBadRequest, "BAD_AMOUNT", "amount must be between 0.01 and 10 USDC", nil)
	}
	w, err := h.wallet(c, req.Token)
	if err != nil || w == nil {
		return respond.Err(c, http.StatusNotFound, "NO_WALLET", "join the arena first", nil)
	}
	if w.Secret == "" {
		return respond.Err(c, http.StatusBadRequest, "PASSKEY_WALLET", "sign this bet with your passkey", nil)
	}
	mu := h.lock(w.Address)
	if !mu.TryLock() {
		return respond.Err(c, http.StatusConflict, "BUSY", "your last bet is still confirming", nil)
	}
	defer mu.Unlock()

	ctx, cancel := context.WithTimeout(c.Request().Context(), 60*time.Second)
	defer cancel()
	bal, err := h.arena.USDCBalance(ctx, w.Address)
	if err == nil && bal+1e-9 < req.Amount {
		return respond.Err(c, http.StatusBadRequest, "LOW_BALANCE", fmt.Sprintf("you have %.2f USDC; top up first", bal), nil)
	}
	hash, err := h.arena.BetOn(ctx, &stellar.Wallet{Public: w.Address, Secret: w.Secret}, h.market(c), side == "yes", req.Amount)
	if err != nil {
		return respond.Err(c, http.StatusBadGateway, "STELLAR_ERROR", "bet did not go through: "+err.Error(), nil)
	}
	_ = h.repo.SaveBet(ctx, repository.ArenaBet{MarketID: h.market(c), Address: w.Address, Nickname: w.Nickname, Yes: side == "yes", USDC: req.Amount, TxHash: hash})
	h.invalidate()
	newBal, _ := h.arena.USDCBalance(ctx, w.Address)
	return respond.OK(c, map[string]any{"txHash": hash, "txUrl": explorerTx + hash, "usdc": newBal, "side": side, "amount": req.Amount})
}

// TopUp adds 10 demo USDC, at most once a minute per wallet.
func (h *StellarArenaHandler) TopUp(c echo.Context) error {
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
	if last, ok := h.topup.Load(w.Address); ok && time.Since(last.(time.Time)) < time.Minute {
		return respond.Err(c, http.StatusTooManyRequests, "SLOW_DOWN", "one top-up a minute", nil)
	}
	mu := h.lock(w.Address)
	if !mu.TryLock() {
		return respond.Err(c, http.StatusConflict, "BUSY", "your last transaction is still confirming", nil)
	}
	defer mu.Unlock()
	ctx, cancel := context.WithTimeout(c.Request().Context(), 60*time.Second)
	defer cancel()
	var hash string
	if w.Secret == "" { // passkey smart wallet: mint straight to the contract
		hash, err = h.arena.MintTo(ctx, w.Address, 10)
	} else {
		hash, err = h.arena.TopUp(ctx, &stellar.Wallet{Public: w.Address, Secret: w.Secret}, "10")
	}
	if err != nil {
		return respond.Err(c, http.StatusBadGateway, "STELLAR_ERROR", err.Error(), nil)
	}
	h.topup.Store(w.Address, time.Now())
	bal, _ := h.arena.USDCBalance(ctx, w.Address)
	return respond.OK(c, map[string]any{"txHash": hash, "txUrl": explorerTx + hash, "usdc": bal})
}

func (h *StellarArenaHandler) invalidate() {
	h.stateMu.Lock()
	h.stateAt = time.Time{}
	h.stateMu.Unlock()
}

// State is what every screen polls: market totals from the contract, counts
// and the latest bets. Cached for two seconds so a full room is cheap.
func (h *StellarArenaHandler) State(c echo.Context) error {
	if !h.ready(c) {
		return nil
	}
	marketID := h.market(c)
	h.stateMu.Lock()
	defer h.stateMu.Unlock()
	if h.stateVal != nil && h.stateVal["marketId"] == marketID && time.Since(h.stateAt) < 2*time.Second {
		return respond.OK(c, h.stateVal)
	}
	ctx, cancel := context.WithTimeout(c.Request().Context(), 15*time.Second)
	defer cancel()
	m, err := h.arena.GetMarketByID(ctx, marketID)
	if err != nil {
		if h.stateVal != nil && h.stateVal["marketId"] == marketID {
			return respond.OK(c, h.stateVal)
		}
		return respond.Err(c, http.StatusBadGateway, "STELLAR_ERROR", err.Error(), nil)
	}
	players, bets, _ := h.repo.Counts(ctx, marketID)
	recent, _ := h.repo.RecentBets(ctx, marketID, 12)
	feed := make([]map[string]any, 0, len(recent))
	for _, b := range recent {
		feed = append(feed, map[string]any{
			"nickname": b.Nickname, "address": b.Address[:4] + "…" + b.Address[len(b.Address)-4:],
			"side": map[bool]string{true: "yes", false: "no"}[b.Yes], "usdc": b.USDC,
			"txUrl": explorerTx + b.TxHash, "at": b.CreatedAt,
		})
	}
	total := m.YesUSDC + m.NoUSDC
	yesPct := 50.0
	if total > 0 {
		yesPct = math.Round(m.YesUSDC/total*1000) / 10
	}
	cfg := h.arena
	h.stateVal = map[string]any{
		"marketId": marketID, "question": m.Question,
		"status": map[uint32]string{0: "open", 1: "resolved", 2: "cancelled"}[m.Status], "winningYes": m.WinningYes, "endTime": m.EndTime,
		"yesUsdc": m.YesUSDC, "noUsdc": m.NoUSDC, "totalUsdc": total, "yesPct": yesPct,
		"players": players, "bets": bets, "recent": feed,
		"sponsor": cfg.SponsorAddress(), "network": "testnet",
		"updatedAt": time.Now().UTC(),
	}
	if m.Status == 1 {
		if res, err := h.repo.Resolution(ctx, marketID); err == nil && res != nil {
			h.stateVal["resolution"] = map[string]any{
				"digest": res.DigestHex, "txUrl": explorerTx + res.TxHash,
				"evidenceUrl": "https://callit.my/v1/stellar/arena/evidence?market=" + marketID,
			}
		}
	}
	h.stateAt = time.Now()
	return respond.OK(c, h.stateVal)
}
