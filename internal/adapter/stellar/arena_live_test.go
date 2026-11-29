package stellar

import (
	"context"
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
