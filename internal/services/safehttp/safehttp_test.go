package safehttp

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPublicIP(t *testing.T) {
	for ip, want := range map[string]bool{
		"8.8.8.8": true, "2800:3f0:4001::1": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false, "169.254.169.254": false,
		"100.64.0.1": false, "0.0.0.0": false, "0.1.2.3": false, "255.255.255.255": false, "198.18.0.1": false, "192.0.0.8": false, "240.0.0.1": false,
		"::1": false, "fd00:ec2::254": false, "fe80::1": false, "::ffff:169.254.169.254": false,
		"64:ff9b::a9fe:a9fe": false, "2002:a9fe:a9fe::1": false,
	} {
		if got := PublicIP(net.ParseIP(ip)); got != want {
			t.Errorf("PublicIP(%s) = %v", ip, got)
		}
	}
	if PublicIP(nil) {
		t.Error("nil no es pública")
	}
}

func TestClientRefusesInternalAddresses(t *testing.T) {
	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer server.Close()
	client := NewClient(2 * time.Second)
	for _, target := range []string{server.URL, "http://localhost:1/", "http://169.254.169.254/latest/meta-data/", "file:///etc/passwd"} {
		if resp, err := client.Get(target); err == nil {
			resp.Body.Close()
			t.Errorf("%s respondió %d", target, resp.StatusCode)
		}
	}
	if hits != 0 {
		t.Fatalf("llegó %d veces al servidor interno", hits)
	}
}
