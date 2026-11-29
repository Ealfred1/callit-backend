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
	_, err := r.db.Exec(ctx, `INSERT INTO stellar_arena_bets (address,nickname,yes,usdc,tx_hash) VALUES ($1,$2,$3,$4,$5)`,
		b.Address, b.Nickname, b.Yes, b.USDC, b.TxHash)
	return err
}

func (r *ArenaRepository) RecentBets(ctx context.Context, limit int) ([]ArenaBet, error) {
	rows, err := r.db.Query(ctx, `SELECT address,nickname,yes,usdc::float8,tx_hash,created_at FROM stellar_arena_bets ORDER BY created_at DESC LIMIT $1`, limit)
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

func (r *ArenaRepository) Counts(ctx context.Context) (players, bets int, err error) {
	err = r.db.QueryRow(ctx, `SELECT (SELECT count(*) FROM stellar_arena_wallets), (SELECT count(*) FROM stellar_arena_bets)`).Scan(&players, &bets)
	return
}
