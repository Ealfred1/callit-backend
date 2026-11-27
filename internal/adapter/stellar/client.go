package stellar

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Config struct {
	Network           string `json:"network"`
	SorobanRPCURL     string `json:"sorobanRpcUrl"`
	HorizonURL        string `json:"horizonUrl"`
	FriendbotURL      string `json:"friendbotUrl"`
	MarketContractID  string `json:"marketContractId"`
	UsdcContractID    string `json:"usdcContractId"`
	AdminPublicKey    string `json:"adminPublicKey"`
	SponsorPublicKey  string `json:"sponsorPublicKey"`
	NetworkPassphrase string `json:"networkPassphrase"`
}

func DefaultTestnetConfig() Config {
	return Config{
		Network:           "testnet",
		SorobanRPCURL:     "https://soroban-testnet.stellar.org",
		HorizonURL:        "https://horizon-testnet.stellar.org",
		FriendbotURL:      "https://friendbot.stellar.org",
		MarketContractID:  "CAQG6UE4TJ2HLV6BRMMA5AF3J6ITPUTIGE4YE65YX72C4NRGIOSVXPLR",
		UsdcContractID:    "CBMBJ6LCVRM2QYV2HNBZW3PE6NMUAG57ZHO5QUE3L4RDCRBROY24LBMJ",
		AdminPublicKey:    "GDSDQNTOS5LU7ZXVPGNLQDKZFYBPWUQ6P2NNUZEW5OBHUERBC7UPJGM5",
		SponsorPublicKey:  "GAHXFG2GDKR5GFSEXM553IR67DNAA3EJNZLYNZBYXJOBNP3E67DGQXVA",
		NetworkPassphrase: "Test SDF Network ; September 2015",
	}
}

type Client struct {
	cfg        Config
	httpClient *http.Client
}

func NewClient(cfg Config) *Client {
	return &Client{
		cfg: cfg,
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
		},
	}
}

func (c *Client) GetConfig() Config {
	return c.cfg
}

// FundTestnetAccount triggers Friendbot to fund a user's testnet wallet with XLM.
func (c *Client) FundTestnetAccount(ctx context.Context, address string) error {
	address = strings.TrimSpace(address)
	if address == "" {
		return fmt.Errorf("stellar address is required")
	}

	url := fmt.Sprintf("%s?addr=%s", c.cfg.FriendbotURL, address)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("create friendbot request: %w", err)
	}

	res, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("friendbot request failed: %w", err)
	}
	defer res.Body.Close()

	if res.StatusCode >= 300 {
		body, _ := io.ReadAll(res.Body)
		return fmt.Errorf("friendbot error (%d): %s", res.StatusCode, string(body))
	}

	return nil
}

// CallRPC invokes a standard JSON-RPC method on Soroban RPC.
func (c *Client) CallRPC(ctx context.Context, method string, params any) (json.RawMessage, error) {
	reqBody := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	}

	raw, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("marshal rpc request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.SorobanRPCURL, bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("create rpc request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	res, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rpc post failed: %w", err)
	}
	defer res.Body.Close()

	var rpcRes struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}

	if err := json.NewDecoder(res.Body).Decode(&rpcRes); err != nil {
		return nil, fmt.Errorf("decode rpc response: %w", err)
	}

	if rpcRes.Error != nil {
		return nil, fmt.Errorf("rpc error %d: %s", rpcRes.Error.Code, rpcRes.Error.Message)
	}

	return rpcRes.Result, nil
}

// GetHealth queries Soroban RPC health.
func (c *Client) GetHealth(ctx context.Context) (map[string]any, error) {
	raw, err := c.CallRPC(ctx, "getHealth", nil)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}
