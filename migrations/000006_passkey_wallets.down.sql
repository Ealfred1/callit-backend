DROP INDEX IF EXISTS stellar_arena_wallets_credential;
ALTER TABLE stellar_arena_wallets DROP COLUMN IF EXISTS public_key;
ALTER TABLE stellar_arena_wallets DROP COLUMN IF EXISTS credential_id;
