package netutil

import (
	"context"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

var DefaultLocalProxyPorts = []int{7897, 7890, 10809, 2080, 10808, 1080}

type LocalProxyCandidate struct {
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
	URL      string `json:"url"`
}

func SniffLocalProxies(ctx context.Context, host string, ports []int) []LocalProxyCandidate {
	if ctx == nil {
		ctx = context.Background()
	}
	if host = strings.TrimSpace(host); host == "" {
		host = "127.0.0.1"
	}
	if len(ports) == 0 {
		ports = DefaultLocalProxyPorts
	}
	seen, slots := map[int]bool{}, make([]LocalProxyCandidate, len(ports))
	var wg sync.WaitGroup
	for i, p := range ports {
		if p < 1 || p > 65535 || seen[p] {
			continue
		}
		seen[p] = true
		wg.Add(1)
		go func(idx, port int) {
			defer wg.Done()
			addr := net.JoinHostPort(host, strconv.Itoa(port))
			pCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
			defer cancel()
			pDL, _ := pCtx.Deadline()
			s1DL := time.Now().Add(110 * time.Millisecond)
			if pDL.Before(s1DL) {
				s1DL = pDL
			}
			var buf [16]byte
			c, err := (&net.Dialer{Deadline: s1DL}).DialContext(pCtx, "tcp", addr)
			if err != nil {
				return
			}
			_ = c.SetDeadline(s1DL)
			_, wErr := c.Write([]byte("GET / HTTP/1.1\r\n\r\n"))
			n, _ := c.Read(buf[:])
			_ = c.Close()
			if wErr == nil && n >= 7 && strings.HasPrefix(string(buf[:n]), "HTTP/1.") {
				slots[idx] = LocalProxyCandidate{Port: port, Protocol: "http", URL: "http://" + addr}
				return
			}
			if c2, err := (&net.Dialer{Deadline: pDL}).DialContext(pCtx, "tcp", addr); err == nil {
				defer c2.Close()
				_ = c2.SetDeadline(pDL)
				if _, err = c2.Write([]byte{0x05, 0x01, 0x00}); err == nil {
					if _, err = io.ReadFull(c2, buf[:2]); err == nil && buf[0] == 0x05 && (buf[1] == 0x00 || buf[1] == 0x02) {
						slots[idx] = LocalProxyCandidate{Port: port, Protocol: "socks5", URL: "socks5://" + addr}
					}
				}
			}
		}(i, p)
	}
	wg.Wait()
	var out []LocalProxyCandidate
	for _, c := range slots {
		if c.Protocol != "" {
			out = append(out, c)
		}
	}
	return out
}
