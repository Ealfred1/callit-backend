# Callit backend

Go API (Echo, pgx, PostgreSQL) for Callit, a mobile prediction market. Live at `https://api.callit.my/v1`, proxied at `https://callit.my/v1`.

## Stellar arena (testnet)

The live arena at [callit.my/live](https://callit.my/live) and the app's "Live on Stellar" screen run on these endpoints, under `/v1/stellar/arena`:

| Endpoint | What it does |
| :--- | :--- |
| `GET state` | Market totals read from the Soroban contract, the latest bets, and, once resolved, the winner plus links to the evidence and the resolution transaction |
| `POST passkey/register` | Deploys a `passkey_account` smart account for a WebAuthn public key and sends it 10 demo USDC |
| `POST passkey/login` | Finds the wallet for a passkey credential |
| `POST passkey/prepare` | Builds a bet or claim and returns the Soroban auth payload for the passkey to sign |
| `POST passkey/submit` | Attaches the WebAuthn assertion and submits; `__check_auth` verifies it on chain |
| `POST join` | Quick wallet: a classic account with a USDC trustline and 10 demo USDC, key held by the server |
| `POST bet`, `POST claim`, `POST topup`, `GET me` | Quick-wallet actions and balance |
| `GET evidence?market=` | The exact evidence report whose SHA-256 is stored on chain (`X-Truth-Digest` header) |
| `POST admin/resolve` | Resolves the active market with `{outcome, summary, sources}`; needs `X-Arena-Admin` |
| `POST admin/market` | Creates a market (or switches to an existing one) and makes it active; needs `X-Arena-Admin` |

Players pay no fees: every transaction is paid by the sponsor account, either as a fee-bump or as the transaction source.

Check a resolution yourself:

```bash
curl -s "https://callit.my/v1/stellar/arena/evidence?market=rehearsal_78620" | shasum -a 256
# equals the truth_digest stored on chain for that market
```

### Tests

```bash
go test ./...
# Live testnet lifecycle (create, bet, resolve, claim; passkey deploy, sign, bet, claim):
STELLAR_ADMIN_SECRET=... STELLAR_SPONSOR_SECRET=... go test ./internal/adapter/stellar -run Live -v
```

## Other features

- NEAR Intents 1-Click deposits (`/v1/near/*`)
- FossaPay naira bank-transfer funding with a reconciler and USDC payouts
- Panta (Solana) markets and orders, AI market compiler, truth-consensus entries

## Run

```bash
cp .env.example .env   # fill in the values
go run ./cmd/migrate
go run ./cmd/api
```

MIT License.
