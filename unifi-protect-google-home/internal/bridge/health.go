package bridge

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// refreshStaleAfter is how long the camera refresh loop may go without
// finishing a Refresh before the health check fails. The loop starts one
// every bootstrapInterval (10 s), and one that fails still returns within
// about a minute (a re-login and a bootstrap, 30 s each at most), so only
// a stuck loop goes this long.
const refreshStaleAfter = 3 * time.Minute

// Health is the setup.HealthChecker of the running bridge: what /healthz,
// and so the Supervisor's watchdog, asks. It fails only for faults a restart can fix: the
// camera refresh loop has stopped finishing (a deadlock or a hung call), or
// the public endpoint Google calls no longer answers. An unreachable
// console or internet does not fail it; the loop keeps running and
// retrying then.
type Health struct {
	rec        *Reconciler
	probeURL   string
	client     *http.Client
	staleAfter time.Duration
}

// NewHealth wires a Health for the bridge listening on listenAddr
// (bridge.listen_addr).
func NewHealth(rec *Reconciler, listenAddr string) *Health {
	return &Health{
		rec:        rec,
		probeURL:   healthzURL(listenAddr),
		client:     &http.Client{Timeout: 3 * time.Second},
		staleAfter: refreshStaleAfter,
	}
}

// Check implements setup.HealthChecker.
func (h *Health) Check(ctx context.Context) error {
	if age := h.rec.sinceRefresh(); age > h.staleAfter {
		return fmt.Errorf("camera refresh loop stuck: no refresh has finished for %s", age.Round(time.Second))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.probeURL, nil)
	if err != nil {
		return err
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return fmt.Errorf("public endpoint not answering: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("public endpoint %s answered HTTP %d", h.probeURL, resp.StatusCode)
	}
	return nil
}

// healthzURL is the public listener's /healthz as reached from inside the
// container: a wildcard listen address is probed on loopback.
func healthzURL(listenAddr string) string {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		host, port = "", "8099"
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz"
}
