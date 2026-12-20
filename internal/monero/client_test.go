package monero

import (
	"errors"
	"testing"
)

func TestNormalizeRPCURL(t *testing.T) {
	tests := map[string]string{
		"http://127.0.0.1:18088":           "http://127.0.0.1:18088",
		"http://127.0.0.1:18088/":          "http://127.0.0.1:18088",
		"http://127.0.0.1:18088/json_rpc":  "http://127.0.0.1:18088",
		"http://127.0.0.1:18088/json_rpc/": "http://127.0.0.1:18088",
		"  http://node.local:38088  ":      "http://node.local:38088",
	}
	for input, want := range tests {
		if got := NormalizeRPCURL(input); got != want {
			t.Fatalf("NormalizeRPCURL(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestValidateRPCURL(t *testing.T) {
	valid := []string{
		"",
		"http://127.0.0.1:18088",
		"http://127.0.0.1:18088/json_rpc",
		"https://[::1]:18088",
		"http://node.local:38088",
		"http://wallet-rpc:18088",
		"http://10.0.0.5/proxy",
	}
	for _, input := range valid {
		if err := ValidateRPCURL(input); err != nil {
			t.Errorf("ValidateRPCURL(%q) = %v, want nil", input, err)
		}
	}

	invalid := []string{
		"ftp://127.0.0.1:18088",
		"file:///etc/passwd",
		"http://user:pass@127.0.0.1:18088",
		"http://127.0.0.1:18088?x=1",
		"http://127.0.0.1:18088#frag",
		"http://127.0.0.1:99999",
		"http://",
		"not-a-url",
		"http://127.0.0.1:18088/foo bar",
	}
	for _, input := range invalid {
		if err := ValidateRPCURL(input); err == nil {
			t.Errorf("ValidateRPCURL(%q) = nil, want error", input)
		}
	}
}

func TestCheckRPCAddress(t *testing.T) {
	allowed := []string{
		"127.0.0.1:18088",
		"[::1]:18088",
		"10.1.2.3:18088",
		"172.16.0.5:18088",
		"192.168.1.10:18088",
		"100.64.1.2:18088",
		"[fd00::1]:18088",
	}
	for _, address := range allowed {
		if err := checkRPCAddress(address); err != nil {
			t.Errorf("checkRPCAddress(%q) = %v, want nil", address, err)
		}
	}

	rejected := []string{
		"8.8.8.8:443",
		"1.1.1.1:443",
		"169.254.169.254:80",
		"[fe80::1]:80",
		"[2606:4700:4700::1111]:443",
		"0.0.0.0:18088",
	}
	for _, address := range rejected {
		if err := checkRPCAddress(address); err == nil {
			t.Errorf("checkRPCAddress(%q) = nil, want error", address)
		}
	}
}

func TestClientRejectsInvalidRPCURL(t *testing.T) {
	client := NewClient("file:///etc/passwd", "", "")
	_, err := client.GetHeight()
	if !errors.Is(err, ErrInvalidRPCURL) {
		t.Fatalf("GetHeight() error = %v, want ErrInvalidRPCURL", err)
	}
}
