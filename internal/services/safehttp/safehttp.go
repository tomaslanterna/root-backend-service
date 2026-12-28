// Package safehttp arma clientes HTTP para leer URLs que no escribimos nosotros (links de ticketeras, páginas de
// eventos). Se niega a conectarse a direcciones internas: si no, un link a http://169.254.169.254/ hacía que el
// servidor leyera las credenciales de la EC2.
package safehttp

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

const maxRedirects = 5

// Rangos que IsPrivate y compañía no cubren: compartidos, reservados y los de IPv6 que llevan una IPv4 adentro.
var reservedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"),
}

// PublicIP dice si la dirección es de internet.
func PublicIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	for _, prefix := range reservedPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

// Transport revisa la IP al conectar, después de resolver el nombre: cubre los redirects y un DNS que cambia de
// respuesta. No usa proxy: con uno, la dirección revisada sería la del proxy.
func Transport() *http.Transport {
	dialer := &net.Dialer{
		Timeout: 8 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if !PublicIP(net.ParseIP(host)) {
				return fmt.Errorf("dirección no permitida: %s", host)
			}
			return nil
		},
	}
	return &http.Transport{
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConns:          10,
	}
}

// NewClient es un cliente con Transport y un tope de redirects.
func NewClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: Transport(),
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("demasiadas redirecciones")
			}
			return nil
		},
	}
}
