-- Live showcase arena on Stellar testnet: one demo wallet per visitor, and
-- the bets placed through it. Testnet only; secrets never touch mainnet funds.
CREATE TABLE IF NOT EXISTS stellar_arena_wallets (
    token       text PRIMARY KEY,
    address     text NOT NULL UNIQUE,
    secret      text NOT NULL,
    nickname    text NOT NULL DEFAULT '',
    funding_tx  text NOT NULL DEFAULT '',
    ip          text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS stellar_arena_bets (
    id          bigserial PRIMARY KEY,
    address     text NOT NULL,
    nickname    text NOT NULL DEFAULT '',
    yes         boolean NOT NULL,
    usdc        numeric(18,7) NOT NULL,
    tx_hash     text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_arena_bets_created ON stellar_arena_bets (created_at DESC);
