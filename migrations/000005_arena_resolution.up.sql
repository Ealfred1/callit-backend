-- Evidence reports behind each resolution. The SHA-256 of `report` is the
-- truth_digest stored on chain, so anyone can re-hash and check it.
CREATE TABLE IF NOT EXISTS stellar_arena_resolutions (
    market_id   text PRIMARY KEY,
    outcome_yes boolean NOT NULL,
    digest_hex  text NOT NULL,
    report      text NOT NULL,
    tx_hash     text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS stellar_arena_settings (
    key   text PRIMARY KEY,
    value text NOT NULL
);
