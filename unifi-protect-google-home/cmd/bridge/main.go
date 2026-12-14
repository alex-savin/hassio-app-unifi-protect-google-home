// Command bridge is the UniFi Protect → Google Home add-on entrypoint.
// All domain logic lives in internal/bridge; this file is flags, config,
// construction, and lifecycle.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/api"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/bridge"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/config"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/ghome"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/hls"
	mp4srv "github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/mp4"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/oauth"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/setup"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/streams"
	"github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/unifi"
	wrtc "github.com/alex-savin/hassio-app-unifi-protect-google-home/internal/webrtc"
)

// slogWriter routes stdlib `log` output through slog so existing log.Printf
// call sites are subject to the configured level filter. Messages are emitted
// at Info — adjust individual call sites to use slog directly when finer
// granularity is needed.
type slogWriter struct{}

func (slogWriter) Write(p []byte) (int, error) {
	slog.Info(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

func parseLogLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func main() {
	os.Exit(run())
}

// connectProtect logs in and loads the first bootstrap, retrying with
// backoff while the controller is unreachable: after a power cut Home
// Assistant is usually back well before a UDM/UNVR, and exiting would halt
// the add-on (see the s6 finish script) until someone restarted it by hand.
// Rejected credentials are returned at once instead — retrying them would
// get this host's IP throttled by UniFi OS. Returns nil without connecting
// if ctx ends first. onRetry, if set, is told about each failed attempt.
func connectProtect(ctx context.Context, uc *unifi.Client, rec *bridge.Reconciler, onRetry func(error)) error {
	const maxBackoff = 2 * time.Minute
	backoff := 5 * time.Second
	for {
		err := uc.Login(ctx)
		if err == nil {
			_, err = rec.Refresh(ctx)
		}
		if err == nil || ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, unifi.ErrAuthRejected) {
			return err
		}
		log.Printf("unifi: controller not reachable yet (%v); retrying in %s", err, backoff)
		if onRetry != nil {
			onRetry(err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// configNotice explains a config.Load failure to the setup page: a missing
// UniFi console or account gets the first-run wizard, anything else (say a
// missing public_base_url, which the wizard cannot set) is shown as is.
func configNotice(path string, err error) setup.Notice {
	if c, perr := config.LoadPartial(path); perr == nil &&
		(c.UniFi.Host == "" || c.UniFi.Username == "" || c.UniFi.Password == "") {
		return setup.Notice{Kind: setup.NoticeUnconfigured}
	}
	return setup.Notice{Kind: setup.NoticeConfig, Detail: err.Error()}
}

// setupOnly keeps the add-on alive on the ingress setup UI alone, so a
// configuration problem can be fixed from the browser instead of halting
// the add-on. Without a setup UI (local runs) it exits with an error.
func setupOnly(ctx context.Context, setupSrv *setup.Server) int {
	if setupSrv == nil {
		return 1
	}
	log.Printf("running in setup-only mode — open the add-on Web UI to fix the UniFi Protect settings")
	<-ctx.Done()
	return 0
}

func run() int {
	optsPath := flag.String("options", "/data/options.json", "Path to HA add-on options.json")
	setupAddr := flag.String("setup-addr", "0.0.0.0:8100", "Listen address for the ingress setup UI")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Best-effort: start the ingress setup server whenever the Supervisor
	// token is available. It runs alongside the public bridge so users can
	// reconfigure credentials at any time. When the config below fails to
	// load (fresh install / missing UniFi creds), we stay alive on this
	// server alone until the user finishes the setup flow.
	setupSrv := setup.New()
	var setupHTTP *http.Server
	if setupSrv != nil {
		setupHTTP = &http.Server{
			Addr:              *setupAddr,
			Handler:           setup.IngressOnly(setupSrv.Routes()),
			ReadHeaderTimeout: 10 * time.Second,
		}
		go func() {
			log.Printf("setup UI listening on %s (ingress)", *setupAddr)
			if err := setupHTTP.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Printf("setup http: %v", err)
			}
		}()
		defer func() {
			shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = setupHTTP.Shutdown(shutCtx)
		}()
	}

	cfg, err := config.Load(*optsPath)
	if err != nil {
		log.Printf("config: %v", err)
		setupSrv.SetNotice(configNotice(*optsPath, err))
		return setupOnly(ctx, setupSrv)
	}

	lvl := parseLogLevel(cfg.Bridge.LogLevel)
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl})))
	log.SetFlags(0)
	log.SetOutput(slogWriter{})
	slog.Info("bridge starting", "log_level", lvl.String())

	uc := unifi.New(cfg.UniFi)

	registry := streams.NewRegistry()
	src := bridge.NewCameraSource(cfg.Bridge.ExposedCameras)
	if n := len(cfg.Bridge.ExposedCameras); n > 0 {
		log.Printf("camera exposure: %d camera(s) explicitly allowed via bridge.exposed_cameras", n)
	} else {
		log.Printf("camera exposure: bridge.exposed_cameras is empty — all cameras advertised to Google Home")
	}

	var hg *ghome.HomeGraph
	if cfg.Google.HomeGraphEnabled() {
		hg, err = ghome.NewHomeGraph(cfg.Google.ProjectID, []byte(cfg.Google.ServiceAccountJSON))
		if err != nil {
			log.Printf("homegraph: %v", err)
			return 1
		}
		if hg == nil {
			log.Printf("homegraph: no service account configured — RequestSync/ReportState disabled")
		} else {
			saProj := hg.ServiceAccountProjectID()
			log.Printf("homegraph: service account %s (sa project_id=%s, config project_id=%s)",
				hg.ServiceAccountEmail(), saProj, cfg.Google.ProjectID)
			if cfg.Google.ProjectID != "" && saProj != "" && cfg.Google.ProjectID != saProj {
				log.Printf("homegraph: WARNING google.project_id (%s) does not match service account project_id (%s) — requestSync will likely return 500 INTERNAL until they agree and that project owns the Smart Home action",
					cfg.Google.ProjectID, saProj)
			}
		}
	} else {
		log.Printf("homegraph: disabled via google.enable_homegraph=false")
	}

	rec := bridge.NewReconciler(uc, registry, src, hg, cfg.Bridge.AgentUserID, cfg.UniFi.VerifyTLS, cfg.Bridge.WSEventLog)
	rec.SetStreamQuality(cfg.Bridge.StreamQuality)
	log.Printf("protect ws: event log level = %s", rec.WSEventLog())
	log.Printf("stream quality: %s", cfg.Bridge.StreamQuality)

	setupSrv.SetNotice(setup.Notice{Kind: setup.NoticeConnecting, Host: cfg.UniFi.Host})
	err = connectProtect(ctx, uc, rec, func(err error) {
		setupSrv.SetNotice(setup.Notice{Kind: setup.NoticeConnecting, Host: cfg.UniFi.Host, Detail: err.Error()})
	})
	if err != nil {
		log.Printf("unifi: %v", err)
		setupSrv.SetNotice(setup.Notice{Kind: setup.NoticeAuth, Host: cfg.UniFi.Host, Detail: err.Error()})
		return setupOnly(ctx, setupSrv)
	}
	if ctx.Err() != nil {
		return 0
	}
	if uc.AuthUserCloudOnly() {
		setupSrv.SetNotice(setup.Notice{Kind: setup.NoticeCloudAccount, Host: cfg.UniFi.Host})
		log.Printf("unifi: the configured account is a Ubiquiti cloud (SSO) user; " +
			"Protect rejects API access for cloud accounts. Create a local UniFi OS " +
			"admin account at https://<controller>/users and reconfigure the add-on.")
		return setupOnly(ctx, setupSrv)
	}
	if v, mac := uc.NVRInfo(); v != "" {
		log.Printf("unifi: connected to NVR %s (Protect %s)", mac, v)
	}
	log.Printf("loaded %d camera(s)", len(src.Snapshot()))

	fulfill := &ghome.Handler{Source: src, AgentUserID: cfg.Bridge.AgentUserID}

	// Conditionally fire HomeGraph RequestSync on startup. We only call it
	// when the SYNC fingerprint (device list + advertised capabilities)
	// differs from the one we persisted at the last successful sync —
	// HomeGraph's per-project RequestSync quota is small (a few hundred
	// per day) and restart loops would otherwise exhaust it and earn a
	// 429 RESOURCE_EXHAUSTED, which is exactly what production logged on
	// 0.3.21. The reconciler still fires RequestSync on live add/remove
	// while the bridge is running.
	syncStatePath := filepath.Join(filepath.Dir(*optsPath), "sync_state.json")
	if hg != nil {
		go bridge.StartupRequestSync(hg, fulfill, cfg.Bridge.AgentUserID, syncStatePath)
	}

	// Expose live runtime state to the ingress setup UI so the side-panel
	// page can render NVR info, the live camera list, and Google linkage.
	if setupSrv != nil {
		status := bridge.NewStatus(cfg, uc, src, fulfill, hg, rec, syncStatePath)
		setupSrv.SetSnapshots(status)
		setupSrv.SetStatus(status)
		setupSrv.SetCameraApplier(bridge.NewCameraApplier(src, hg, cfg.Bridge.AgentUserID))
		setupSrv.SetWSLogApplier(bridge.NewWSLogApplier(rec))
	}

	go rec.Poll(ctx)

	// The master secret is auto-generated (32 random bytes persisted next
	// to options.json) when bridge.stream_token_secret is left blank, so
	// users are never pushed to invent a weak one. OAuth tokens and stream
	// URLs are signed with separate keys derived from it: a leaked stream
	// URL can never be parlayed into an OAuth token (or vice versa), even
	// though both ultimately come from one configured secret.
	master, err := bridge.LoadOrCreateSecret(cfg.Bridge.StreamTokenSecret,
		filepath.Join(filepath.Dir(*optsPath), "stream_secret"))
	if err != nil {
		log.Printf("stream secret: %v", err)
		return 1
	}
	oauthKey := bridge.DeriveKey(master, "oauth-tokens-v1")
	streamKey := bridge.DeriveKey(master, "stream-urls-v1")

	oauthSrv := oauth.New(cfg.Google.OAuthClientID, cfg.Google.OAuthClientSecret, cfg.Bridge.ConsentPassword, oauthKey)
	factory := wrtc.NewFactory()
	hlsSrv := hls.NewServer(src.RTSPURLOf)
	defer hlsSrv.Shutdown()
	mp4Srv := mp4srv.NewServer(src.RTSPURLOf)
	defer mp4Srv.Shutdown()
	apiSrv := &api.Server{
		PublicBaseURL:     cfg.Bridge.PublicBaseURL,
		StreamTokenSecret: streamKey,
		OAuth:             oauthSrv,
		Fulfill:           fulfill,
		Registry:          registry,
		WebRTC:            factory,
		HLS:               hlsSrv,
		MP4:               mp4Srv,
		Allowed:           src.IsAllowed,
	}
	src.SetSignaling(apiSrv)
	src.OnStreamsChanged(func() {
		hlsSrv.Prune()
		mp4Srv.Prune()
	})

	// ReadTimeout bounds how long a client may take to send a request
	// (slow-body attacks on /oauth/*); it does not limit how long a
	// response may stream. No WriteTimeout: HLS/MP4 responses stream
	// indefinitely, and the MP4 handler sets per-write deadlines instead.
	httpSrv := &http.Server{
		Addr:              cfg.Bridge.ListenAddr,
		Handler:           apiSrv.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// Listen before serving, so the watchdog's health check is registered
	// only once the public endpoint it probes accepts connections.
	ln, err := net.Listen("tcp", cfg.Bridge.ListenAddr)
	if err != nil {
		log.Printf("http: %v", err)
		return 1
	}
	srvErr := make(chan error, 1)
	go func() {
		log.Printf("listening on %s", cfg.Bridge.ListenAddr)
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			srvErr <- err
		}
	}()
	setupSrv.SetHealth(bridge.NewHealth(rec, cfg.Bridge.ListenAddr))

	select {
	case <-ctx.Done():
	case err := <-srvErr:
		log.Printf("http: %v", err)
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		return 1
	}

	log.Printf("shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutCtx)
	return 0
}
