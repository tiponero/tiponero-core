package monero

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/icholy/digest"
)

var ErrNotConfigured = errors.New("wallet RPC not configured")
var ErrInvalidRPCURL = errors.New("invalid wallet RPC URL")

var (
	cgnatRange    = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}
	rpcURLPattern = regexp.MustCompile(`^https?://(\[[0-9A-Fa-f:]+\]|[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?)(:[0-9]{1,5})?(/[A-Za-z0-9._~%!$&'()*+,;=:@/-]*)?$`)
)

const rpcTimeout = 30 * time.Second

type Client struct {
	url  string
	http *http.Client
}

func NewClient(rawURL, username, password string) *Client {
	transport := newRPCTransport()
	c := &Client{
		url:  NormalizeRPCURL(rawURL),
		http: &http.Client{Timeout: rpcTimeout, Transport: transport},
	}
	if username != "" {
		c.http.Transport = &digest.Transport{
			Username:  username,
			Password:  password,
			Transport: transport,
		}
	}
	return c
}

func newRPCTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = (&net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			return checkRPCAddress(address)
		},
	}).DialContext
	return transport
}

func checkRPCAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("invalid wallet RPC address: %w", err)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("invalid wallet RPC address: %q is not an IP address", host)
	}
	if ip.IsLoopback() || ip.IsPrivate() || cgnatRange.Contains(ip) {
		return nil
	}
	return fmt.Errorf("wallet RPC target %s is not on a loopback or private network", ip)
}

func (c *Client) CreateAddress(label string) (string, uint64, error) {
	var result CreateAddressResult
	err := c.call("create_address", CreateAddressParams{
		AccountIndex: 0,
		Label:        label,
	}, &result)
	return result.Address, result.AddressIndex, err
}

func (c *Client) GetTransfers() (*GetTransfersResult, error) {
	var result GetTransfersResult
	err := c.call("get_transfers", GetTransfersParams{
		In:      true,
		Pending: true,
		Pool:    true,
	}, &result)
	return &result, err
}

func (c *Client) GetHeight() (uint64, error) {
	var result GetHeightResult
	err := c.call("get_height", nil, &result)
	return result.Height, err
}

func (c *Client) OpenWallet(filename, password string) error {
	var result struct{}
	return c.call("open_wallet", OpenWalletParams{
		Filename: filename,
		Password: password,
	}, &result)
}

func (c *Client) URL() string {
	return c.url
}

func NormalizeRPCURL(raw string) string {
	u := strings.TrimSpace(raw)
	u = strings.TrimRight(u, "/")
	u = strings.TrimSuffix(u, "/json_rpc")
	return strings.TrimRight(u, "/")
}

// ValidateRPCURL checks the wallet RPC base URL. An empty URL is allowed so
// callers can clear the wallet configuration.
func ValidateRPCURL(raw string) error {
	normalized := NormalizeRPCURL(raw)
	if normalized == "" {
		return nil
	}
	if !rpcURLPattern.MatchString(normalized) {
		return fmt.Errorf("%w: must be an http or https URL without credentials, query, or fragment", ErrInvalidRPCURL)
	}
	u, err := url.Parse(normalized)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRPCURL, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w: scheme must be http or https", ErrInvalidRPCURL)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("%w: host is required", ErrInvalidRPCURL)
	}
	if u.User != nil {
		return fmt.Errorf("%w: user info is not allowed", ErrInvalidRPCURL)
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("%w: port must be between 1 and 65535", ErrInvalidRPCURL)
		}
	}
	return nil
}

func (c *Client) call(method string, params any, result any) error {
	baseURL := c.url
	if baseURL == "" {
		return ErrNotConfigured
	}
	if !rpcURLPattern.MatchString(baseURL) {
		return ErrInvalidRPCURL
	}
	if err := ValidateRPCURL(baseURL); err != nil {
		return err
	}

	body, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      "0",
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}

	req, err := http.NewRequest("POST", baseURL+"/json_rpc", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("rpc call %s: %w", method, err)
	}
	defer func() { _ = resp.Body.Close() }()

	var envelope rpcResponse[json.RawMessage]
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	if envelope.Error != nil {
		return envelope.Error
	}

	return json.Unmarshal(envelope.Result, result)
}

// GenerateFromKeys creates a wallet file inside the wallet-rpc wallet
// directory. With no spend key the result is a view-only wallet, which is the
// only kind Tiponero creates.
func (c *Client) GenerateFromKeys(p GenerateFromKeysParams) error {
	var result struct {
		Address string `json:"address"`
	}
	return c.call("generate_from_keys", p, &result)
}
