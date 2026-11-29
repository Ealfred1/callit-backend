-- Bets belong to a market, so a fresh market starts with an empty feed.
ALTER TABLE stellar_arena_bets ADD COLUMN IF NOT EXISTS market_id text NOT NULL DEFAULT 'lagos_showcase';
CREATE INDEX IF NOT EXISTS stellar_arena_bets_market ON stellar_arena_bets (market_id, created_at DESC);
