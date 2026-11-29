package repository

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ArenaWallet is a visitor's testnet demo wallet.
type ArenaWallet struct {
	Token, Address, Secret, Nickname, FundingTx string
}

// ArenaBet is one bet placed in the live arena.
type ArenaBet struct {
	MarketID  string    `json:"-"`
	Address   string    `json:"address"`
	Nickname  string    `json:"nickname"`
	Yes       bool      `json:"yes"`
	USDC      float64   `json:"usdc"`
	TxHash    string    `json:"txHash"`
	CreatedAt time.Time `json:"createdAt"`
}

type ArenaRepository struct{ db *pgxpool.Pool }

func NewArenaRepository(db *pgxpool.Pool) *ArenaRepository { return &ArenaRepository{db: db} }

func (r *ArenaRepository) SaveWallet(ctx context.Context, w ArenaWallet, ip string) error {
	_, err := r.db.Exec(ctx, `INSERT INTO stellar_arena_wallets (token,address,secret,nickname,funding_tx,ip) VALUES ($1,$2,$3,$4,$5,$6)`,
		w.Token, w.Address, w.Secret, w.Nickname, w.FundingTx, ip)
	return err
}

func (r *ArenaRepository) WalletByToken(ctx context.Context, token string) (*ArenaWallet, error) {
	w := &ArenaWallet{}
	err := r.db.QueryRow(ctx, `SELECT token,address,secret,nickname,funding_tx FROM stellar_arena_wallets WHERE token=$1`, token).
		Scan(&w.Token, &w.Address, &w.Secret, &w.Nickname, &w.FundingTx)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return w, err
}

func (r *ArenaRepository) RecentJoinsFromIP(ctx context.Context, ip string, since time.Duration) (int, error) {
	var n int
	err := r.db.QueryRow(ctx, `SELECT count(*) FROM stellar_arena_wallets WHERE ip=$1 AND created_at > now() - make_interval(secs => $2)`, ip, since.Seconds()).Scan(&n)
	return n, err
}

func (r *ArenaRepository) SaveBet(ctx context.Context, b ArenaBet) error {
	_, err := r.db.Exec(ctx, `INSERT INTO stellar_arena_bets (address,nickname,yes,usdc,tx_hash,market_id) VALUES ($1,$2,$3,$4,$5,$6)`,
		b.Address, b.Nickname, b.Yes, b.USDC, b.TxHash, b.MarketID)
	return err
}

func (r *ArenaRepository) RecentBets(ctx context.Context, marketID string, limit int) ([]ArenaBet, error) {
	rows, err := r.db.Query(ctx, `SELECT address,nickname,yes,usdc::float8,tx_hash,created_at FROM stellar_arena_bets WHERE market_id=$1 ORDER BY created_at DESC LIMIT $2`, marketID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArenaBet
	for rows.Next() {
		var b ArenaBet
		if err := rows.Scan(&b.Address, &b.Nickname, &b.Yes, &b.USDC, &b.TxHash, &b.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// Counts returns the distinct players and the bets in one market.
func (r *ArenaRepository) Counts(ctx context.Context, marketID string) (players, bets int, err error) {
	err = r.db.QueryRow(ctx, `SELECT count(DISTINCT address), count(*) FROM stellar_arena_bets WHERE market_id=$1`, marketID).Scan(&players, &bets)
	return
}

// ArenaResolution is the evidence behind a resolved market.
type ArenaResolution struct {
	MarketID   string    `json:"marketId"`
	OutcomeYes bool      `json:"outcomeYes"`
	DigestHex  string    `json:"digest"`
	Report     string    `json:"-"`
	TxHash     string    `json:"txHash"`
	CreatedAt  time.Time `json:"createdAt"`
}

func (r *ArenaRepository) SaveResolution(ctx context.Context, res ArenaResolution) error {
	_, err := r.db.Exec(ctx, `INSERT INTO stellar_arena_resolutions (market_id,outcome_yes,digest_hex,report,tx_hash) VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (market_id) DO UPDATE SET outcome_yes=EXCLUDED.outcome_yes, digest_hex=EXCLUDED.digest_hex, report=EXCLUDED.report, tx_hash=EXCLUDED.tx_hash`,
		res.MarketID, res.OutcomeYes, res.DigestHex, res.Report, res.TxHash)
	return err
}

func (r *ArenaRepository) Resolution(ctx context.Context, marketID string) (*ArenaResolution, error) {
	res := &ArenaResolution{}
	err := r.db.QueryRow(ctx, `SELECT market_id,outcome_yes,digest_hex,report,tx_hash,created_at FROM stellar_arena_resolutions WHERE market_id=$1`, marketID).
		Scan(&res.MarketID, &res.OutcomeYes, &res.DigestHex, &res.Report, &res.TxHash, &res.CreatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return res, err
}

func (r *ArenaRepository) Setting(ctx context.Context, key string) (string, error) {
	var v string
	err := r.db.QueryRow(ctx, `SELECT value FROM stellar_arena_settings WHERE key=$1`, key).Scan(&v)
	if err == pgx.ErrNoRows {
		return "", nil
	}
	return v, err
}

func (r *ArenaRepository) SetSetting(ctx context.Context, key, value string) error {
	_, err := r.db.Exec(ctx, `INSERT INTO stellar_arena_settings (key,value) VALUES ($1,$2) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`, key, value)
	return err
}

// SavePasskeyWallet stores a passkey smart wallet (no secret).
func (r *ArenaRepository) SavePasskeyWallet(ctx context.Context, w ArenaWallet, credentialID, publicKeyHex, ip string) error {
	_, err := r.db.Exec(ctx, `INSERT INTO stellar_arena_wallets (token,address,secret,nickname,funding_tx,ip,credential_id,public_key) VALUES ($1,$2,'',$3,$4,$5,$6,$7)`,
		w.Token, w.Address, w.Nickname, w.FundingTx, ip, credentialID, publicKeyHex)
	return err
}

// WalletByCredential finds the wallet for a passkey credential id.
func (r *ArenaRepository) WalletByCredential(ctx context.Context, credentialID string) (*ArenaWallet, error) {
	w := &ArenaWallet{}
	err := r.db.QueryRow(ctx, `SELECT token,address,secret,nickname,funding_tx FROM stellar_arena_wallets WHERE credential_id=$1`, credentialID).
		Scan(&w.Token, &w.Address, &w.Secret, &w.Nickname, &w.FundingTx)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return w, err
}
