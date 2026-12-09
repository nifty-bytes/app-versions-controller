// Command service runs app-versions-controller: an in-cluster API that stores app
// image tags and blueprints in S3 and renders them into the ConfigMap read by Flux.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nifty-bytes/app-versions-controller/internal/config"
	apihttp "github.com/nifty-bytes/app-versions-controller/internal/http"
	"github.com/nifty-bytes/app-versions-controller/internal/http/controllers"
	"github.com/nifty-bytes/app-versions-controller/internal/http/middleware"
	"github.com/nifty-bytes/app-versions-controller/internal/kube"
	"github.com/nifty-bytes/app-versions-controller/internal/logger"
	"github.com/nifty-bytes/app-versions-controller/internal/oidc"
	"github.com/nifty-bytes/app-versions-controller/internal/registry"
	"github.com/nifty-bytes/app-versions-controller/internal/repositories"
	"github.com/nifty-bytes/app-versions-controller/internal/runners"
	"github.com/nifty-bytes/app-versions-controller/internal/s3"
	"github.com/nifty-bytes/app-versions-controller/internal/services"
	"github.com/nifty-bytes/app-versions-controller/internal/tracer"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(version)
	if err != nil {
		return err
	}
	log := logger.New(cfg.LogLevel)
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownTelemetry, err := tracer.Setup(ctx, cfg.OtelEnabled, cfg.OtelServiceName, version)
	if err != nil {
		return err
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdownTelemetry(c); err != nil {
			log.Error("telemetry shutdown", "err", err)
		}
	}()

	traced := func(peer string) func(http.RoundTripper) http.RoundTripper {
		return func(rt http.RoundTripper) http.RoundTripper { return tracer.NewTransport(rt, peer) }
	}

	bucket, err := s3.New(cfg.S3Endpoint, cfg.S3Region, cfg.S3Bucket, cfg.S3AccessKey, cfg.S3SecretKey,
		tracer.NewTransport(nil, "s3"))
	if err != nil {
		return err
	}
	store := repositories.NewApps(bucket, cfg.S3Prefix)

	var cm services.ConfigMapWriter
	var reviewer middleware.TokenReviewer
	var kubeClient *kube.Client
	if cfg.KubeDisabled {
		log.Warn("KUBE_DISABLED is set: the ConfigMap is logged instead of applied, and Kubernetes tokens are not accepted")
		cm = logWriter{log}
	} else {
		kc, err := kube.NewInCluster(traced("kubernetes"))
		if err != nil {
			return err
		}
		cm, reviewer, kubeClient = kc, kc, kc
	}

	var tags services.TagChecker
	if cfg.RegistryURL != "" {
		tags = registry.New(cfg.RegistryURL, cfg.RegistryUsername, cfg.RegistryPassword, tracer.NewTransport(nil, "registry"))
	} else {
		log.Warn("REGISTRY_URL is not set: image tags are not checked")
	}

	svc := services.NewApps(cfg, store, cm, tags, log)

	auth := &middleware.Authenticator{
		GitHub: &oidc.Verifier{
			Issuer:        cfg.OIDCIssuer,
			Audience:      cfg.OIDCAudience,
			AllowedOwners: cfg.AllowedOwners,
			AllowedRefs:   cfg.AllowedRefs,
			HTTP:          &http.Client{Transport: tracer.NewTransport(nil, "github"), Timeout: 15 * time.Second},
		},
		Kube:                 reviewer,
		AdminRepositories:    cfg.AdminRepositories,
		AdminServiceAccounts: cfg.AdminServiceAccounts,
		Log:                  log,
	}

	var ready atomic.Bool
	handler := apihttp.Routes(
		&controllers.Apps{Service: svc, Log: log},
		&controllers.Health{Version: version, Ready: &ready},
		auth, log,
	)
	srv := apihttp.NewServer(cfg.ListenAddr, handler)

	go syncLoop(ctx, svc, cfg.SyncInterval, &ready, log)

	if cfg.RunnersEnabled {
		if kubeClient == nil {
			log.Warn("RUNNERS_ENABLED is ignored because KUBE_DISABLED is set")
		} else {
			gh := &runners.GitHub{
				BaseURL: cfg.GitHubAPIURL,
				Token:   cfg.GitHubToken,
				HTTP:    &http.Client{Transport: tracer.NewTransport(nil, "github"), Timeout: 30 * time.Second},
			}
			if s := cfg.GitHubTokenSecret; s != "" {
				p := strings.Split(s, "/")
				gh.TokenSource = func(ctx context.Context) (string, error) {
					return kubeClient.SecretValue(ctx, p[0], p[1], p[2])
				}
			} else if cfg.GitHubToken == "" {
				log.Warn("no GitHub token: only public repositories get runners")
			}
			rec := &runners.Reconciler{
				GitHub:    gh,
				Kube:      kubeClient,
				Owner:     cfg.RunnersOwner,
				File:      cfg.RunnersFile,
				Namespace: cfg.RunnersNamespace,
				Template:  cfg.RunnersTemplate,
				Replicas:  cfg.RunnersReplicas,
				Log:       log,
			}
			go rec.Loop(ctx, cfg.RunnersInterval)
		}
	}

	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.ListenAddr, "version", version, "environment", cfg.Environment,
			"configmap", cfg.ConfigMapNamespace+"/"+cfg.ConfigMapName)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
		close(errc)
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	c, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return srv.Shutdown(c)
}

// syncLoop renders at startup (retrying until it works, which marks the pod
// ready) and then every interval, so a restored bucket object is picked up.
func syncLoop(ctx context.Context, svc *services.Apps, interval time.Duration, ready *atomic.Bool, log *slog.Logger) {
	backoff := time.Second
	for !ready.Load() {
		if err := svc.Render(ctx, "startup"); err != nil {
			log.Error("initial render failed", "err", err, "retry_in", backoff.String())
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, time.Minute)
			continue
		}
		ready.Store(true)
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := svc.Render(ctx, "sync"); err != nil {
				log.Error("periodic render failed", "err", err)
			}
		}
	}
}

type logWriter struct{ log *slog.Logger }

func (l logWriter) ApplyConfigMap(ctx context.Context, ns, name string, _, data map[string]string) error {
	l.log.InfoContext(ctx, "would apply configmap", "configmap", ns+"/"+name, "values.yaml", data["values.yaml"])
	return nil
}
