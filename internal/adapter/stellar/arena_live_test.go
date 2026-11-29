package stellar

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"testing"
	"time"
)

// Live end-to-end run on Stellar testnet. Needs STELLAR_ADMIN_SECRET and
// STELLAR_SPONSOR_SECRET; skipped otherwise.
func TestArenaLive(t *testing.T) {
	admin, sponsor := os.Getenv("STELLAR_ADMIN_SECRET"), os.Getenv("STELLAR_SPONSOR_SECRET")
	if admin == "" || sponsor == "" {
		t.Skip("set STELLAR_ADMIN_SECRET and STELLAR_SPONSOR_SECRET to run")
	}
	a, err := NewArena(DefaultTestnetConfig(), admin, sponsor, "lagos_showcase")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	before, err := a.GetMarket(ctx)
	if err != nil {
		t.Fatal("get market:", err)
	}
	w, err := a.NewWallet(ctx)
	if err != nil {
		t.Fatal("new wallet:", err)
	}
	t.Logf("wallet %s funded in tx %s", w.Public, w.TxHash)
	bal, err := a.USDCBalance(ctx, w.Public)
	if err != nil || bal != 10 {
		t.Fatalf("balance %v err %v", bal, err)
	}
	hash, err := a.Bet(ctx, w, true, 2)
	if err != nil {
		t.Fatal("bet:", err)
	}
	t.Logf("bet tx %s", hash)
	after, err := a.GetMarket(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.YesUSDC < before.YesUSDC+2 {
		t.Fatalf("yes pool %v -> %v", before.YesUSDC, after.YesUSDC)
	}
	bal, _ = a.USDCBalance(ctx, w.Public)
	t.Logf("market yes %.2f no %.2f, wallet balance now %.2f", after.YesUSDC, after.NoUSDC, bal)
}

// Full lifecycle on a throwaway market: create, two opposite bets, resolve
// with an evidence digest, winner claims the pool minus the 2% fee.
func TestArenaResolveAndClaimLive(t *testing.T) {
	admin, sponsor := os.Getenv("STELLAR_ADMIN_SECRET"), os.Getenv("STELLAR_SPONSOR_SECRET")
	if admin == "" || sponsor == "" {
		t.Skip("set STELLAR_ADMIN_SECRET and STELLAR_SPONSOR_SECRET to run")
	}
	a, err := NewArena(DefaultTestnetConfig(), admin, sponsor, "lagos_showcase")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	id := fmt.Sprintf("t%d", time.Now().Unix())
	if _, err := a.CreateMarket(ctx, id, "Lifecycle test market?", uint64(time.Now().Add(24*time.Hour).Unix()), 200); err != nil {
		t.Fatal("create:", err)
	}
	winner, err := a.NewWallet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	loser, err := a.NewWallet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.BetOn(ctx, winner, id, true, 3); err != nil {
		t.Fatal("bet yes:", err)
	}
	if _, err := a.BetOn(ctx, loser, id, false, 2); err != nil {
		t.Fatal("bet no:", err)
	}
	digest := sha256.Sum256([]byte("evidence report for " + id))
	rh, err := a.Resolve(ctx, id, true, digest, "https://callit.my/v1/stellar/arena/evidence?market="+id)
	if err != nil {
		t.Fatal("resolve:", err)
	}
	m, err := a.GetMarketByID(ctx, id)
	if err != nil || m.Status != 1 || !m.WinningYes {
		t.Fatalf("market after resolve: %+v err %v", m, err)
	}
	ch, err := a.Claim(ctx, winner, id)
	if err != nil {
		t.Fatal("claim:", err)
	}
	bal, _ := a.USDCBalance(ctx, winner.Public)
	pos, _ := a.GetPosition(ctx, id, winner.Public)
	t.Logf("market %s resolved in %s, claim %s, winner balance %.2f, claimed %v", id, rh, ch, bal, pos.Claimed)
	if bal < 11.89 || bal > 11.91 || !pos.Claimed {
		t.Fatalf("expected 11.90 after payout of 4.90, got %.4f claimed=%v", bal, pos.Claimed)
	}
}
