package stellar

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"time"

	protocol "github.com/stellar/go-stellar-sdk/protocols/rpc"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/txnbuild"
	"github.com/stellar/go-stellar-sdk/xdr"
)

// PasskeyWasmHash is the uploaded passkey_account contract (callit-contracts).
const PasskeyWasmHash = "e6f51b9e7df3cd8f801f3ac0529e3a6c6e40c4b753ea6e81fe1aceea5c92228c"

// Passkey smart wallets: each passkey gets its own Soroban smart account whose
// __check_auth verifies WebAuthn (secp256r1) signatures. Callit deploys and
// pays for it; only the passkey can authorise spending from it.

// PasskeyPublicKey turns a WebAuthn SPKI public key (from
// response.getPublicKey()) into the 65-byte uncompressed point.
func PasskeyPublicKey(spki []byte) ([]byte, error) {
	pub, err := x509.ParsePKIXPublicKey(spki)
	if err != nil {
		return nil, fmt.Errorf("public key: %w", err)
	}
	ec, ok := pub.(*ecdsa.PublicKey)
	if !ok || ec.Curve != elliptic.P256() {
		return nil, errors.New("passkey must use P-256 (ES256)")
	}
	return elliptic.Marshal(elliptic.P256(), ec.X, ec.Y), nil //nolint:staticcheck // uncompressed SEC1 is what the contract stores
}

func (a *Arena) networkID() xdr.Hash { return xdr.Hash(sha256.Sum256([]byte(a.cfg.NetworkPassphrase))) }

func (a *Arena) sponsorAddr() xdr.ScAddress {
	acc := xdr.MustAddress(a.sponsor.Address())
	return xdr.ScAddress{Type: xdr.ScAddressTypeScAddressTypeAccount, AccountId: &acc}
}

func (a *Arena) passkeyPreimage(pub65 []byte) xdr.ContractIdPreimage {
	salt := sha256.Sum256(pub65)
	return xdr.ContractIdPreimage{
		Type:        xdr.ContractIdPreimageTypeContractIdPreimageFromAddress,
		FromAddress: &xdr.ContractIdPreimageFromAddress{Address: a.sponsorAddr(), Salt: xdr.Uint256(salt)},
	}
}

// PasskeyAddress is the deterministic C... address for a passkey.
func (a *Arena) PasskeyAddress(pub65 []byte) (string, error) {
	pre := xdr.HashIdPreimage{
		Type:       xdr.EnvelopeTypeEnvelopeTypeContractId,
		ContractId: &xdr.HashIdPreimageContractId{NetworkId: a.networkID(), ContractIdPreimage: a.passkeyPreimage(pub65)},
	}
	raw, err := pre.MarshalBinary()
	if err != nil {
		return "", err
	}
	id := sha256.Sum256(raw)
	return strkey.Encode(strkey.VersionByteContract, id[:])
}

var sponsorSeq sync.Mutex // transactions with the sponsor as source share its sequence
var adminSeq sync.Mutex   // transactions with the issuer as source share its sequence

// DeployPasskeyWallet deploys the smart account for a passkey (idempotent)
// and funds it with demo USDC. It returns the contract address and the
// deploy and funding transaction hashes.
func (a *Arena) DeployPasskeyWallet(ctx context.Context, pub65 []byte, usdc float64) (string, string, string, error) {
	addr, err := a.PasskeyAddress(pub65)
	if err != nil {
		return "", "", "", err
	}
	var deployHash string
	if _, err := a.read(ctx, mustContract(addr), "public_key", nil); err != nil {
		wasm, _ := hex.DecodeString(PasskeyWasmHash)
		var wh xdr.Hash
		copy(wh[:], wasm)
		key := xdr.ScBytes(pub65)
		hf := xdr.HostFunction{
			Type: xdr.HostFunctionTypeHostFunctionTypeCreateContractV2,
			CreateContractV2: &xdr.CreateContractArgsV2{
				ContractIdPreimage: a.passkeyPreimage(pub65),
				Executable:         xdr.ContractExecutable{Type: xdr.ContractExecutableTypeContractExecutableWasm, WasmHash: &wh},
				ConstructorArgs:    []xdr.ScVal{{Type: xdr.ScValTypeScvBytes, Bytes: &key}},
			},
		}
		deployHash, err = a.sponsorInvoke(ctx, hf, nil, "")
		if err != nil {
			return "", "", "", fmt.Errorf("deploy passkey wallet: %w", err)
		}
	}
	fundHash, err := a.MintTo(ctx, addr, usdc)
	if err != nil {
		return addr, deployHash, "", fmt.Errorf("fund passkey wallet: %w", err)
	}
	return addr, deployHash, fundHash, nil
}

// MintTo sends demo USDC from the issuer to any address (SAC transfer from
// the issuer mints).
func (a *Arena) MintTo(ctx context.Context, to string, usdc float64) (string, error) {
	from, _ := accountScVal(a.admin.Address())
	dst, err := accountScVal(to)
	if err != nil {
		return "", err
	}
	adminSeq.Lock() // many people signing up at once must not reuse the issuer's sequence number
	defer adminSeq.Unlock()
	tx, err := a.invoke(ctx, a.admin, a.token, "transfer", []xdr.ScVal{from, dst, i128ScVal(ToUnits(usdc))})
	if err != nil {
		return "", err
	}
	return a.sponsorAndSend(ctx, tx, tx.BaseFee())
}

func mustContract(id string) xdr.ScAddress {
	a, _ := contractAddress(id)
	return a
}

// PendingPasskeyCall is a contract call waiting for the passkey's signature.
type PendingPasskeyCall struct {
	ID        string
	Wallet    string
	Challenge []byte // the Soroban authorization payload (WebAuthn challenge)
	hf        xdr.HostFunction
	entry     xdr.SorobanAuthorizationEntry
	created   time.Time
}

type pendingStore struct {
	mu sync.Mutex
	m  map[string]*PendingPasskeyCall
}

var pending = &pendingStore{m: map[string]*PendingPasskeyCall{}}

func (p *pendingStore) put(c *PendingPasskeyCall) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, v := range p.m {
		if time.Since(v.created) > 5*time.Minute {
			delete(p.m, k)
		}
	}
	p.m[c.ID] = c
}

func (p *pendingStore) take(id string) *PendingPasskeyCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	c := p.m[id]
	delete(p.m, id)
	if c != nil && time.Since(c.created) > 5*time.Minute {
		return nil
	}
	return c
}

// PreparePasskeyBet builds buy_position for a passkey wallet and returns the
// challenge the passkey must sign.
func (a *Arena) PreparePasskeyBet(ctx context.Context, wallet, marketID string, yes bool, usdc float64) (*PendingPasskeyCall, error) {
	user, err := accountScVal(wallet)
	if err != nil {
		return nil, err
	}
	outcome := yes
	return a.preparePasskey(ctx, wallet, "buy_position", []xdr.ScVal{user, symbolScVal(marketID), {Type: xdr.ScValTypeScvBool, B: &outcome}, i128ScVal(ToUnits(usdc))})
}

// PreparePasskeyClaim builds claim for a passkey wallet.
func (a *Arena) PreparePasskeyClaim(ctx context.Context, wallet, marketID string) (*PendingPasskeyCall, error) {
	user, err := accountScVal(wallet)
	if err != nil {
		return nil, err
	}
	return a.preparePasskey(ctx, wallet, "claim", []xdr.ScVal{user, symbolScVal(marketID)})
}

func (a *Arena) preparePasskey(ctx context.Context, wallet, fn string, args []xdr.ScVal) (*PendingPasskeyCall, error) {
	hf := xdr.HostFunction{
		Type:           xdr.HostFunctionTypeHostFunctionTypeInvokeContract,
		InvokeContract: &xdr.InvokeContractArgs{ContractAddress: a.contract, FunctionName: xdr.ScSymbol(fn), Args: args},
	}
	sim, err := a.simulate(ctx, hf, nil, "")
	if err != nil {
		return nil, err
	}
	if len(sim.Results) == 0 || sim.Results[0].AuthXDR == nil {
		return nil, errors.New("simulation returned no authorization")
	}
	var entry *xdr.SorobanAuthorizationEntry
	for _, s := range *sim.Results[0].AuthXDR {
		var e xdr.SorobanAuthorizationEntry
		if err := xdr.SafeUnmarshalBase64(s, &e); err != nil {
			return nil, err
		}
		if e.Credentials.Type == xdr.SorobanCredentialsTypeSorobanCredentialsAddress {
			entry = &e
			break
		}
	}
	if entry == nil {
		return nil, errors.New("no passkey authorization needed")
	}
	entry.Credentials.Address.SignatureExpirationLedger = xdr.Uint32(sim.LatestLedger + 100)
	pre := xdr.HashIdPreimage{
		Type: xdr.EnvelopeTypeEnvelopeTypeSorobanAuthorization,
		SorobanAuthorization: &xdr.HashIdPreimageSorobanAuthorization{
			NetworkId:                 a.networkID(),
			Nonce:                     entry.Credentials.Address.Nonce,
			SignatureExpirationLedger: entry.Credentials.Address.SignatureExpirationLedger,
			Invocation:                entry.RootInvocation,
		},
	}
	raw, err := pre.MarshalBinary()
	if err != nil {
		return nil, err
	}
	payload := sha256.Sum256(raw)
	idb := make([]byte, 16)
	_, _ = rand.Read(idb)
	c := &PendingPasskeyCall{ID: hex.EncodeToString(idb), Wallet: wallet, Challenge: payload[:], hf: hf, entry: *entry, created: time.Now()}
	pending.put(c)
	return c, nil
}

// ChallengeB64 is the challenge as base64url, how WebAuthn reports it.
func (c *PendingPasskeyCall) ChallengeB64() string {
	return base64.RawURLEncoding.EncodeToString(c.Challenge)
}

// SubmitPasskey attaches the WebAuthn assertion and submits the call.
func (a *Arena) SubmitPasskey(ctx context.Context, id, wallet string, authData, clientData, derSig []byte) (string, error) {
	c := pending.take(id)
	if c == nil || c.Wallet != wallet {
		return "", errors.New("this request expired, try again")
	}
	sig, err := lowSRaw(derSig)
	if err != nil {
		return "", err
	}
	ad, cd, sg := xdr.ScBytes(authData), xdr.ScBytes(clientData), xdr.ScBytes(sig)
	sym := func(s string) xdr.ScVal {
		v := xdr.ScSymbol(s)
		return xdr.ScVal{Type: xdr.ScValTypeScvSymbol, Sym: &v}
	}
	m := xdr.ScMap{ // contracttype struct: fields as a map sorted by name
		{Key: sym("authenticator_data"), Val: xdr.ScVal{Type: xdr.ScValTypeScvBytes, Bytes: &ad}},
		{Key: sym("client_data_json"), Val: xdr.ScVal{Type: xdr.ScValTypeScvBytes, Bytes: &cd}},
		{Key: sym("signature"), Val: xdr.ScVal{Type: xdr.ScValTypeScvBytes, Bytes: &sg}},
	}
	mp := &m
	entry := c.entry
	entry.Credentials.Address.Signature = xdr.ScVal{Type: xdr.ScValTypeScvMap, Map: &mp}
	return a.sponsorInvoke(ctx, c.hf, []xdr.SorobanAuthorizationEntry{entry}, protocol.AuthModeEnforce)
}

// lowSRaw converts a DER ECDSA signature to r||s with s in the lower half.
func lowSRaw(der []byte) ([]byte, error) {
	var s struct{ R, S *big.Int }
	if _, err := asn1.Unmarshal(der, &s); err != nil {
		return nil, fmt.Errorf("signature: %w", err)
	}
	n := elliptic.P256().Params().N
	if s.S.Cmp(new(big.Int).Rsh(n, 1)) > 0 {
		s.S = new(big.Int).Sub(n, s.S)
	}
	out := make([]byte, 64)
	s.R.FillBytes(out[:32])
	s.S.FillBytes(out[32:])
	return out, nil
}

// simulate runs a host function with the sponsor as source.
func (a *Arena) simulate(ctx context.Context, hf xdr.HostFunction, auth []xdr.SorobanAuthorizationEntry, mode string) (protocol.SimulateTransactionResponse, error) {
	acct, err := a.rpc.LoadAccount(ctx, a.sponsor.Address())
	if err != nil {
		return protocol.SimulateTransactionResponse{}, err
	}
	draft, err := txnbuild.NewTransaction(txnbuild.TransactionParams{
		SourceAccount:        acct,
		IncrementSequenceNum: true,
		BaseFee:              txnbuild.MinBaseFee,
		Preconditions:        txnbuild.Preconditions{TimeBounds: txnbuild.NewTimeout(120)},
		Operations:           []txnbuild.Operation{&txnbuild.InvokeHostFunction{HostFunction: hf, Auth: auth}},
	})
	if err != nil {
		return protocol.SimulateTransactionResponse{}, err
	}
	b64, err := draft.Base64()
	if err != nil {
		return protocol.SimulateTransactionResponse{}, err
	}
	sim, err := a.rpc.SimulateTransaction(ctx, protocol.SimulateTransactionRequest{Transaction: b64, AuthMode: mode})
	if err != nil {
		return sim, fmt.Errorf("simulate: %w", err)
	}
	if sim.Error != "" {
		return sim, fmt.Errorf("simulate: %s", sim.Error)
	}
	return sim, nil
}

// sponsorInvoke simulates, assembles, signs with the sponsor (source and fee
// payer) and submits. With auth == nil the simulated auth is used.
func (a *Arena) sponsorInvoke(ctx context.Context, hf xdr.HostFunction, auth []xdr.SorobanAuthorizationEntry, mode string) (string, error) {
	sponsorSeq.Lock()
	defer sponsorSeq.Unlock()
	sim, err := a.simulate(ctx, hf, auth, mode)
	if err != nil {
		return "", err
	}
	var data xdr.SorobanTransactionData
	if err := xdr.SafeUnmarshalBase64(sim.TransactionDataXDR, &data); err != nil {
		return "", fmt.Errorf("simulate data: %w", err)
	}
	if auth == nil && len(sim.Results) > 0 && sim.Results[0].AuthXDR != nil {
		for _, s := range *sim.Results[0].AuthXDR {
			var e xdr.SorobanAuthorizationEntry
			if err := xdr.SafeUnmarshalBase64(s, &e); err != nil {
				return "", err
			}
			auth = append(auth, e)
		}
	}
	acct, err := a.rpc.LoadAccount(ctx, a.sponsor.Address())
	if err != nil {
		return "", err
	}
	op := &txnbuild.InvokeHostFunction{HostFunction: hf, Auth: auth, Ext: xdr.TransactionExt{V: 1, SorobanData: &data}}
	tx, err := txnbuild.NewTransaction(txnbuild.TransactionParams{
		SourceAccount:        acct,
		IncrementSequenceNum: true,
		BaseFee:              txnbuild.MinBaseFee + int64(float64(sim.MinResourceFee)*1.2),
		Preconditions:        txnbuild.Preconditions{TimeBounds: txnbuild.NewTimeout(120)},
		Operations:           []txnbuild.Operation{op},
	})
	if err != nil {
		return "", err
	}
	tx, err = tx.Sign(a.cfg.NetworkPassphrase, a.sponsor)
	if err != nil {
		return "", err
	}
	return a.send(ctx, tx)
}

func (a *Arena) send(ctx context.Context, tx *txnbuild.Transaction) (string, error) {
	b64, err := tx.Base64()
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
		return sent.Hash, fmt.Errorf("transaction %s", res.Status)
	}
	return sent.Hash, nil
}
