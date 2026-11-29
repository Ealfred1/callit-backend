-- Passkey smart wallets: a Soroban smart account per passkey. No secret is
-- stored; only the passkey can authorise spending.
ALTER TABLE stellar_arena_wallets ADD COLUMN IF NOT EXISTS credential_id text;
ALTER TABLE stellar_arena_wallets ADD COLUMN IF NOT EXISTS public_key text;
CREATE UNIQUE INDEX IF NOT EXISTS stellar_arena_wallets_credential ON stellar_arena_wallets (credential_id) WHERE credential_id IS NOT NULL;
