package stellar

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/stellar/go-stellar-sdk/clients/rpcclient"
	"github.com/stellar/go-stellar-sdk/keypair"
	protocol "github.com/stellar/go-stellar-sdk/protocols/rpc"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/txnbuild"
	"github.com/stellar/go-stellar-sdk/xdr"
)

// Arena runs the live showcase on Stellar testnet with real transactions:
//   - Join: a fresh account (Friendbot XLM), a USDC trustline and 10 demo USDC
//     paid by the issuer, all in one transaction.
//   - Bet: the market contract's buy_position, signed by the visitor.
//
// Every transaction is wrapped in a fee-bump paid by the Callit sponsor
// account, so visitors pay no fees.
type Arena struct {
	cfg      Config
	rpc      *rpcclient.Client
	http     *http.Client
	admin    *keypair.Full // USDC issuer and market admin
	sponsor  *keypair.Full // pays every fee
	usdc     txnbuild.CreditAsset
	contract xdr.ScAddress
	token    xdr.ScAddress
	MarketID string
}

const usdcDecimals = 7

// NewArena needs the admin (USDC issuer) and sponsor secret keys.
func NewArena(cfg Config, adminSecret, sponsorSecret, marketID string) (*Arena, error) {
	admin, err := keypair.ParseFull(strings.TrimSpace(adminSecret))
	if err != nil {
		return nil, fmt.Errorf("admin key: %w", err)
	}
	sponsor, err := keypair.ParseFull(strings.TrimSpace(sponsorSecret))
	if err != nil {
		return nil, fmt.Errorf("sponsor key: %w", err)
	}
	contract, err := contractAddress(cfg.MarketContractID)
	if err != nil {
		return nil, err
	}
	token, err := contractAddress(cfg.UsdcContractID)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{Timeout: 30 * time.Second}
	return &Arena{
		cfg:      cfg,
		rpc:      rpcclient.NewClient(cfg.SorobanRPCURL, hc),
		http:     hc,
		admin:    admin,
		sponsor:  sponsor,
		usdc:     txnbuild.CreditAsset{Code: "USDC", Issuer: admin.Address()},
		contract: contract,
		token:    token,
		MarketID: marketID,
	}, nil
}

func (a *Arena) SponsorAddress() string { return a.sponsor.Address() }

func contractAddress(id string) (xdr.ScAddress, error) {
	raw, err := strkey.Decode(strkey.VersionByteContract, id)
	if err != nil {
		return xdr.ScAddress{}, fmt.Errorf("contract id %s: %w", id, err)
	}
	var cid xdr.ContractId
	copy(cid[:], raw)
	return xdr.ScAddress{Type: xdr.ScAddressTypeScAddressTypeContract, ContractId: &cid}, nil
}

// accountScVal turns a G... account or a C... contract (e.g. a passkey
// smart account) into an address value.
func accountScVal(pub string) (xdr.ScVal, error) {
	if strings.HasPrefix(pub, "C") {
		addr, err := contractAddress(pub)
		if err != nil {
			return xdr.ScVal{}, err
		}
		return xdr.ScVal{Type: xdr.ScValTypeScvAddress, Address: &addr}, nil
	}
	acc, err := xdr.AddressToAccountId(pub)
	if err != nil {
		return xdr.ScVal{}, err
	}
	addr := xdr.ScAddress{Type: xdr.ScAddressTypeScAddressTypeAccount, AccountId: &acc}
	return xdr.ScVal{Type: xdr.ScValTypeScvAddress, Address: &addr}, nil
}

func symbolScVal(s string) xdr.ScVal {
	sym := xdr.ScSymbol(s)
	return xdr.ScVal{Type: xdr.ScValTypeScvSymbol, Sym: &sym}
}

func i128ScVal(v int64) xdr.ScVal {
	parts := xdr.Int128Parts{Hi: 0, Lo: xdr.Uint64(v)}
	return xdr.ScVal{Type: xdr.ScValTypeScvI128, I128: &parts}
}

func i128ToInt64(v xdr.ScVal) int64 {
	if v.I128 == nil {
		return 0
	}
	return int64(v.I128.Lo)
}

// ToUnits turns a USDC amount into 7-decimal base units.
func ToUnits(usdc float64) int64 { return int64(math.Round(usdc * 1e7)) }

// FromUnits turns base units into a USDC amount.
func FromUnits(u int64) float64 { return float64(u) / 1e7 }

// Wallet is a visitor's testnet account.
type Wallet struct {
	Public string `json:"address"`
	Secret string `json:"-"`
	TxHash string `json:"fundingTx"`
}

// NewWallet creates and funds a visitor account. It returns once the
// trustline and the 10 demo USDC are on chain.
func (a *Arena) NewWallet(ctx context.Context) (*Wallet, error) {
	kp := keypair.MustRandom()
	if err := a.friendbot(ctx, kp.Address()); err != nil {
		return nil, err
	}
	acct, err := a.loadAccount(ctx, kp.Address())
	if err != nil {
		return nil, err
	}
	trust, err := a.usdc.ToChangeTrustAsset()
	if err != nil {
		return nil, err
	}
	inner, err := txnbuild.NewTransaction(txnbuild.TransactionParams{
		SourceAccount:        acct,
		IncrementSequenceNum: true,
		BaseFee:              txnbuild.MinBaseFee,
		Preconditions:        txnbuild.Preconditions{TimeBounds: txnbuild.NewTimeout(120)},
		Operations: []txnbuild.Operation{
			&txnbuild.ChangeTrust{Line: trust, Limit: "1000000"},
			&txnbuild.Payment{Destination: kp.Address(), Amount: "10", Asset: a.usdc, SourceAccount: a.admin.Address()},
		},
	})
	if err != nil {
		return nil, err
	}
	inner, err = inner.Sign(a.cfg.NetworkPassphrase, kp, a.admin)
	if err != nil {
		return nil, err
	}
	hash, err := a.sponsorAndSend(ctx, inner, txnbuild.MinBaseFee*2)
	if err != nil {
		return nil, fmt.Errorf("fund wallet: %w", err)
	}
	return &Wallet{Public: kp.Address(), Secret: kp.Seed(), TxHash: hash}, nil
}

// TopUp sends more demo USDC from the issuer (fee sponsored).
func (a *Arena) TopUp(ctx context.Context, w *Wallet, usdc string) (string, error) {
	kp, err := keypair.ParseFull(w.Secret)
	if err != nil {
		return "", err
	}
	acct, err := a.loadAccount(ctx, kp.Address())
	if err != nil {
		return "", err
	}
	inner, err := txnbuild.NewTransaction(txnbuild.TransactionParams{
		SourceAccount:        acct,
		IncrementSequenceNum: true,
		BaseFee:              txnbuild.MinBaseFee,
		Preconditions:        txnbuild.Preconditions{TimeBounds: txnbuild.NewTimeout(120)},
		Operations: []txnbuild.Operation{
			&txnbuild.Payment{Destination: kp.Address(), Amount: usdc, Asset: a.usdc, SourceAccount: a.admin.Address()},
		},
	})
	if err != nil {
		return "", err
	}
	inner, err = inner.Sign(a.cfg.NetworkPassphrase, kp, a.admin)
	if err != nil {
		return "", err
	}
	return a.sponsorAndSend(ctx, inner, txnbuild.MinBaseFee*2)
}

// Bet buys YES or NO in the showcase market with the visitor's own key.
func (a *Arena) Bet(ctx context.Context, w *Wallet, yes bool, usdc float64) (string, error) {
	return a.BetOn(ctx, w, a.MarketID, yes, usdc)
}

// BetOn buys YES or NO in any market.
func (a *Arena) BetOn(ctx context.Context, w *Wallet, marketID string, yes bool, usdc float64) (string, error) {
	kp, err := keypair.ParseFull(w.Secret)
	if err != nil {
		return "", err
	}
	buyer, err := accountScVal(kp.Address())
	if err != nil {
		return "", err
	}
	outcome := yes
	args := []xdr.ScVal{buyer, symbolScVal(marketID), {Type: xdr.ScValTypeScvBool, B: &outcome}, i128ScVal(ToUnits(usdc))}
	inner, err := a.invoke(ctx, kp, a.contract, "buy_position", args)
	if err != nil {
		return "", err
	}
	return a.sponsorAndSend(ctx, inner, inner.BaseFee())
}

// invoke builds, simulates, assembles and signs a contract call whose only
// required auth is the source account.
func (a *Arena) invoke(ctx context.Context, kp *keypair.Full, contract xdr.ScAddress, fn string, args []xdr.ScVal) (*txnbuild.Transaction, error) {
	acct, err := a.loadAccount(ctx, kp.Address())
	if err != nil {
		return nil, err
	}
	op := &txnbuild.InvokeHostFunction{
		HostFunction: xdr.HostFunction{
			Type:           xdr.HostFunctionTypeHostFunctionTypeInvokeContract,
			InvokeContract: &xdr.InvokeContractArgs{ContractAddress: contract, FunctionName: xdr.ScSymbol(fn), Args: args},
		},
		SourceAccount: kp.Address(),
	}
	params := txnbuild.TransactionParams{
		SourceAccount:        acct,
		IncrementSequenceNum: true,
		BaseFee:              txnbuild.MinBaseFee,
		Preconditions:        txnbuild.Preconditions{TimeBounds: txnbuild.NewTimeout(120)},
		Operations:           []txnbuild.Operation{op},
	}
	draft, err := txnbuild.NewTransaction(params)
	if err != nil {
		return nil, err
	}
	b64, err := draft.Base64()
	if err != nil {
		return nil, err
	}
	sim, err := a.rpc.SimulateTransaction(ctx, protocol.SimulateTransactionRequest{Transaction: b64})
	if err != nil {
		return nil, fmt.Errorf("simulate: %w", err)
	}
	if sim.Error != "" {
		return nil, fmt.Errorf("simulate: %s", sim.Error)
	}
	var data xdr.SorobanTransactionData
	if err := xdr.SafeUnmarshalBase64(sim.TransactionDataXDR, &data); err != nil {
		return nil, fmt.Errorf("simulate data: %w", err)
	}
	if len(sim.Results) > 0 && sim.Results[0].AuthXDR != nil {
		for _, s := range *sim.Results[0].AuthXDR {
			var entry xdr.SorobanAuthorizationEntry
			if err := xdr.SafeUnmarshalBase64(s, &entry); err != nil {
				return nil, err
			}
			op.Auth = append(op.Auth, entry)
		}
	}
	op.Ext = xdr.TransactionExt{V: 1, SorobanData: &data}
	// fresh account object: the draft already incremented the sequence
	acct, err = a.loadAccount(ctx, kp.Address())
	if err != nil {
		return nil, err
	}
	params.SourceAccount = acct
	params.BaseFee = txnbuild.MinBaseFee + int64(float64(sim.MinResourceFee)*1.2)
	tx, err := txnbuild.NewTransaction(params)
	if err != nil {
		return nil, err
	}
	return tx.Sign(a.cfg.NetworkPassphrase, kp)
}

// sponsorAndSend wraps the signed inner transaction in a fee-bump paid by the
// sponsor, submits it and waits for the result.
func (a *Arena) sponsorAndSend(ctx context.Context, inner *txnbuild.Transaction, baseFee int64) (string, error) {
	if baseFee < txnbuild.MinBaseFee {
		baseFee = txnbuild.MinBaseFee
	}
	fb, err := txnbuild.NewFeeBumpTransaction(txnbuild.FeeBumpTransactionParams{
		Inner:      inner,
		FeeAccount: a.sponsor.Address(),
		BaseFee:    baseFee,
	})
	if err != nil {
		return "", err
	}
	fb, err = fb.Sign(a.cfg.NetworkPassphrase, a.sponsor)
	if err != nil {
		return "", err
	}
	b64, err := fb.Base64()
	if err != nil {
		return "", err
	}
	sent, err := a.rpc.SendTransaction(ctx, protocol.SendTransactionRequest{Transaction: b64})
	if err != nil {
		return "", fmt.Errorf("send: %w", err)
	}
	if sent.Status == "ERROR" {
		return sent.Hash, fmt.Errorf("rejected: %s", sent.ErrorResultXDR)
	}
	if sent.Status == "TRY_AGAIN_LATER" {
		return sent.Hash, errors.New("network busy, try again")
	}
	pctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	res, err := a.rpc.PollTransaction(pctx, sent.Hash)
	if err != nil {
		return sent.Hash, fmt.Errorf("confirm: %w", err)
	}
	if res.Status != protocol.TransactionStatusSuccess {
		return sent.Hash, fmt.Errorf("transaction %s", strings.ToLower(res.Status))
	}
	return sent.Hash, nil
}

func (a *Arena) loadAccount(ctx context.Context, pub string) (txnbuild.Account, error) {
	var lastErr error
	for i := 0; i < 6; i++ { // a just-funded account can take a ledger to appear
		acct, err := a.rpc.LoadAccount(ctx, pub)
		if err == nil {
			return acct, nil
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
	}
	return nil, fmt.Errorf("load account: %w", lastErr)
}

func (a *Arena) friendbot(ctx context.Context, pub string) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, a.cfg.FriendbotURL+"?addr="+url.QueryEscape(pub), nil)
	res, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("friendbot: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("friendbot HTTP %d", res.StatusCode)
	}
	return nil
}

// Market is the on-chain state of the showcase market.
type Market struct {
	Question   string  `json:"question"`
	YesUSDC    float64 `json:"yesUsdc"`
	NoUSDC     float64 `json:"noUsdc"`
	Status     uint32  `json:"status"` // 0 active, 1 resolved, 2 cancelled
	EndTime    uint64  `json:"endTime"`
	WinningYes bool    `json:"winningYes"`
}

// GetMarket reads the market straight from the contract (simulation only).
func (a *Arena) GetMarket(ctx context.Context) (*Market, error) {
	return a.GetMarketByID(ctx, a.MarketID)
}

// GetMarketByID reads any market from the contract.
func (a *Arena) GetMarketByID(ctx context.Context, marketID string) (*Market, error) {
	v, err := a.read(ctx, a.contract, "get_market", []xdr.ScVal{symbolScVal(marketID)})
	if err != nil {
		return nil, err
	}
	m := &Market{}
	if v.Map == nil || *v.Map == nil {
		return nil, errors.New("unexpected market value")
	}
	for _, e := range **v.Map {
		if e.Key.Sym == nil {
			continue
		}
		switch string(*e.Key.Sym) {
		case "question":
			if e.Val.Str != nil {
				m.Question = string(*e.Val.Str)
			}
		case "total_yes":
			m.YesUSDC = FromUnits(i128ToInt64(e.Val))
		case "total_no":
			m.NoUSDC = FromUnits(i128ToInt64(e.Val))
		case "end_time":
			if e.Val.U64 != nil {
				m.EndTime = uint64(*e.Val.U64)
			}
		case "status":
			if e.Val.U32 != nil {
				m.Status = uint32(*e.Val.U32)
			}
		case "winning_outcome":
			if e.Val.B != nil {
				m.WinningYes = *e.Val.B
			}
		}
	}
	return m, nil
}

// USDCBalance reads a wallet's USDC through the token contract.
func (a *Arena) USDCBalance(ctx context.Context, pub string) (float64, error) {
	who, err := accountScVal(pub)
	if err != nil {
		return 0, err
	}
	v, err := a.read(ctx, a.token, "balance", []xdr.ScVal{who})
	if err != nil {
		return 0, err
	}
	return FromUnits(i128ToInt64(v)), nil
}

// read simulates a view call from the sponsor account and returns its value.
func (a *Arena) read(ctx context.Context, contract xdr.ScAddress, fn string, args []xdr.ScVal) (xdr.ScVal, error) {
	acct, err := a.rpc.LoadAccount(ctx, a.sponsor.Address())
	if err != nil {
		return xdr.ScVal{}, err
	}
	tx, err := txnbuild.NewTransaction(txnbuild.TransactionParams{
		SourceAccount:        acct,
		IncrementSequenceNum: true,
		BaseFee:              txnbuild.MinBaseFee,
		Preconditions:        txnbuild.Preconditions{TimeBounds: txnbuild.NewTimeout(60)},
		Operations: []txnbuild.Operation{&txnbuild.InvokeHostFunction{
			HostFunction: xdr.HostFunction{
				Type:           xdr.HostFunctionTypeHostFunctionTypeInvokeContract,
				InvokeContract: &xdr.InvokeContractArgs{ContractAddress: contract, FunctionName: xdr.ScSymbol(fn), Args: args},
			},
			SourceAccount: a.sponsor.Address(),
		}},
	})
	if err != nil {
		return xdr.ScVal{}, err
	}
	b64, err := tx.Base64()
	if err != nil {
		return xdr.ScVal{}, err
	}
	sim, err := a.rpc.SimulateTransaction(ctx, protocol.SimulateTransactionRequest{Transaction: b64})
	if err != nil {
		return xdr.ScVal{}, err
	}
	if sim.Error != "" {
		return xdr.ScVal{}, errors.New(sim.Error)
	}
	if len(sim.Results) == 0 || sim.Results[0].ReturnValueXDR == nil {
		return xdr.ScVal{}, errors.New("no return value")
	}
	var v xdr.ScVal
	if err := xdr.SafeUnmarshalBase64(*sim.Results[0].ReturnValueXDR, &v); err != nil {
		return xdr.ScVal{}, err
	}
	return v, nil
}

// AdminAddress is the market admin, allowed to create and resolve markets.
func (a *Arena) AdminAddress() string { return a.admin.Address() }

// CreateMarket opens a new market, signed by the admin.
func (a *Arena) CreateMarket(ctx context.Context, marketID, question string, endTime uint64, feeBps uint32) (string, error) {
	creator, err := accountScVal(a.admin.Address())
	if err != nil {
		return "", err
	}
	q := xdr.ScString(question)
	end := xdr.Uint64(endTime)
	fee := xdr.Uint32(feeBps)
	args := []xdr.ScVal{creator, symbolScVal(marketID), {Type: xdr.ScValTypeScvString, Str: &q}, {Type: xdr.ScValTypeScvU64, U64: &end}, {Type: xdr.ScValTypeScvU32, U32: &fee}}
	tx, err := a.invoke(ctx, a.admin, a.contract, "create_market", args)
	if err != nil {
		return "", err
	}
	return a.sponsorAndSend(ctx, tx, tx.BaseFee())
}

// Resolve settles a market and stores the evidence digest on chain.
func (a *Arena) Resolve(ctx context.Context, marketID string, yes bool, digest [32]byte, evidenceURI string) (string, error) {
	caller, err := accountScVal(a.admin.Address())
	if err != nil {
		return "", err
	}
	outcome := yes
	d := xdr.ScBytes(digest[:])
	uri := xdr.ScString(evidenceURI)
	args := []xdr.ScVal{caller, symbolScVal(marketID), {Type: xdr.ScValTypeScvBool, B: &outcome}, {Type: xdr.ScValTypeScvBytes, Bytes: &d}, {Type: xdr.ScValTypeScvString, Str: &uri}}
	tx, err := a.invoke(ctx, a.admin, a.contract, "resolve_market", args)
	if err != nil {
		return "", err
	}
	return a.sponsorAndSend(ctx, tx, tx.BaseFee())
}

// Claim pays out a winning position to the visitor's wallet.
func (a *Arena) Claim(ctx context.Context, w *Wallet, marketID string) (string, error) {
	kp, err := keypair.ParseFull(w.Secret)
	if err != nil {
		return "", err
	}
	user, err := accountScVal(kp.Address())
	if err != nil {
		return "", err
	}
	tx, err := a.invoke(ctx, kp, a.contract, "claim", []xdr.ScVal{user, symbolScVal(marketID)})
	if err != nil {
		return "", err
	}
	return a.sponsorAndSend(ctx, tx, tx.BaseFee())
}

// Position is what one wallet holds in one market.
type Position struct {
	YesUSDC float64 `json:"yesUsdc"`
	NoUSDC  float64 `json:"noUsdc"`
	Claimed bool    `json:"claimed"`
}

// GetPosition reads a wallet's position from the contract.
func (a *Arena) GetPosition(ctx context.Context, marketID, pub string) (*Position, error) {
	who, err := accountScVal(pub)
	if err != nil {
		return nil, err
	}
	v, err := a.read(ctx, a.contract, "get_position", []xdr.ScVal{symbolScVal(marketID), who})
	if err != nil {
		return nil, err
	}
	p := &Position{}
	if v.Map == nil || *v.Map == nil {
		return p, nil
	}
	for _, e := range **v.Map {
		if e.Key.Sym == nil {
			continue
		}
		switch string(*e.Key.Sym) {
		case "yes_amount":
			p.YesUSDC = FromUnits(i128ToInt64(e.Val))
		case "no_amount":
			p.NoUSDC = FromUnits(i128ToInt64(e.Val))
		case "claimed":
			if e.Val.B != nil {
				p.Claimed = *e.Val.B
			}
		}
	}
	return p, nil
}
