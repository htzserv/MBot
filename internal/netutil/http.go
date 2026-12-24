package netutil

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// DialSOCKS5 connects through a local SOCKS5 proxy (e.g. MControl Outbound 127.0.0.1:10808)
// using remote DNS resolution (ATYP=0x03).
func DialSOCKS5(ctx context.Context, proxyAddr, network, addr string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid port: %s", portStr)
	}
	d := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	}
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		conn.Close()
		return nil, err
	}
	resp := make([]byte, 2)
	if _, err := io.ReadFull(conn, resp); err != nil || resp[0] != 0x05 || resp[1] != 0x00 {
		conn.Close()
		return nil, errors.New("socks5 greeting failed")
	}
	if len(host) > 255 {
		conn.Close()
		return nil, errors.New("hostname too long")
	}
	req := make([]byte, 0, 7+len(host))
	req = append(req, 0x05, 0x01, 0x00, 0x03, byte(len(host)))
	req = append(req, host...)
	var pb [2]byte
	binary.BigEndian.PutUint16(pb[:], uint16(port))
	req = append(req, pb[0], pb[1])
	if _, err := conn.Write(req); err != nil {
		conn.Close()
		return nil, err
	}
	hdr := make([]byte, 4)
	if _, err := io.ReadFull(conn, hdr); err != nil {
		conn.Close()
		return nil, err
	}
	if hdr[1] != 0x00 {
		conn.Close()
		return nil, fmt.Errorf("socks5 connect failed (code %d)", hdr[1])
	}
	var skip int
	switch hdr[3] {
	case 0x01:
		skip = 4 + 2
	case 0x03:
		lb := make([]byte, 1)
		if _, err := io.ReadFull(conn, lb); err != nil {
			conn.Close()
			return nil, err
		}
		skip = int(lb[0]) + 2
	case 0x04:
		skip = 16 + 2
	}
	if skip > 0 {
		buf := make([]byte, skip)
		if _, err := io.ReadFull(conn, buf); err != nil {
			conn.Close()
			return nil, err
		}
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// MakeHTTPClient returns an http.Client optionally routed through a SOCKS5 proxy.
func MakeHTTPClient(timeout time.Duration, socksProxy string, insecureTLS bool) *http.Client {
	tr := &http.Transport{
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: insecureTLS},
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          16,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
	}
	px := strings.TrimSpace(socksProxy)
	px = strings.TrimPrefix(px, "socks5h://")
	px = strings.TrimPrefix(px, "socks5://")
	if px != "" {
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return DialSOCKS5(ctx, px, network, addr)
		}
	} else {
		tr.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	return &http.Client{Timeout: timeout, Transport: tr}
}

// IsProxyReachable checks if a local SOCKS5 proxy port (e.g. MControl Outbound) is listening.
func IsProxyReachable(socksProxy string) bool {
	px := strings.TrimSpace(socksProxy)
	px = strings.TrimPrefix(px, "socks5h://")
	px = strings.TrimPrefix(px, "socks5://")
	if px == "" {
		return false
	}
	c, err := net.DialTimeout("tcp", px, 350*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}
