package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/api"
	"github.com/stuttgart-things/machinery-order-service/internal/auth"
	"github.com/stuttgart-things/machinery-order-service/internal/controller"
	"github.com/stuttgart-things/machinery-order-service/internal/delivery"
	"github.com/stuttgart-things/machinery-order-service/internal/ghauth"
	"github.com/stuttgart-things/machinery-order-service/internal/grpcapi"
	"github.com/stuttgart-things/machinery-order-service/internal/machinery"
	"github.com/stuttgart-things/machinery-order-service/internal/notify"
	"github.com/stuttgart-things/machinery-order-service/internal/render"
	"github.com/stuttgart-things/machinery-order-service/internal/web"
)

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func envBool(name string) bool {
	switch strings.ToLower(os.Getenv(name)) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func envDuration(name string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s: want a positive duration like 30s, got %q", name, v)
	}
	return d, nil
}

func setupLogging() {
	level := slog.LevelInfo
	if envBool("DEBUG") {
		level = slog.LevelDebug
	}
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler = slog.NewTextHandler(os.Stderr, opts)
	if os.Getenv("LOG_FORMAT") == "json" {
		h = slog.NewJSONHandler(os.Stderr, opts)
	}
	slog.SetDefault(slog.New(h))
	ctrl.SetLogger(logr.FromSlogHandler(h))
}

// namespace is where the Orders live: ORDER_NAMESPACE, else the pod's.
func namespace() string {
	if ns := os.Getenv("ORDER_NAMESPACE"); ns != "" {
		return ns
	}
	if ns := os.Getenv("POD_NAMESPACE"); ns != "" {
		return ns
	}
	if raw, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace"); err == nil {
		return strings.TrimSpace(string(raw))
	}
	return "machinery-order-service"
}

// listen opens the API and gRPC listeners. TestServe replaces it to hand
// serve listeners it already holds, so no other process can take the ports
// between picking and binding them (#95).
var listen = net.Listen

// controllerOptions are the manager's controller defaults. TestServe runs
// serve more than once in one process (-count) and turns off the check for
// unique controller names there.
var controllerOptions config.Controller

// apiRunnable serves the API on every replica, leader or not.
type apiRunnable struct{ srv *http.Server }

func (a apiRunnable) NeedLeaderElection() bool { return false }

func (a apiRunnable) Start(ctx context.Context) error {
	lis, err := listen("tcp", a.srv.Addr)
	if err != nil {
		return fmt.Errorf("API: %w", err)
	}
	errc := make(chan error, 1)
	go func() { errc <- a.srv.Serve(lis) }()
	slog.Info("API listening", "addr", a.srv.Addr)
	select {
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return a.srv.Shutdown(sctx)
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// grpcRunnable serves the gRPC API on every replica, leader or not.
type grpcRunnable struct {
	srv  *grpc.Server
	addr string
}

func (g grpcRunnable) NeedLeaderElection() bool { return false }

func (g grpcRunnable) Start(ctx context.Context) error {
	lis, err := listen("tcp", g.addr)
	if err != nil {
		return fmt.Errorf("gRPC: %w", err)
	}
	errc := make(chan error, 1)
	go func() { errc <- g.srv.Serve(lis) }()
	slog.Info("gRPC API listening", "addr", g.addr)
	select {
	case <-ctx.Done():
		// Watches never end on their own: give unary calls a moment, then
		// cut the rest.
		stopped := make(chan struct{})
		go func() { g.srv.GracefulStop(); close(stopped) }()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			g.srv.Stop()
		}
		return nil
	case err := <-errc:
		return err
	}
}

func serve(ctx context.Context) error {
	setupLogging()
	ns := namespace()

	renderer, err := render.FromEnv()
	if err != nil {
		return err
	}
	src, apiURL, err := ghauth.FromEnv()
	if err != nil {
		return err
	}
	if src == nil {
		return fmt.Errorf("GitHub access is required: %s/%s/%s (the bot identity) or %s",
			ghauth.EnvAppID, ghauth.EnvAppInstallationID, ghauth.EnvAppPrivateKeyFile, ghauth.EnvToken)
	}
	git, err := delivery.New(apiURL, &http.Client{Timeout: 30 * time.Second, Transport: &ghauth.Transport{Source: src}})
	if err != nil {
		return err
	}
	authCfg, err := auth.LoadConfig()
	if err != nil {
		return err
	}
	authn, err := auth.New(authCfg)
	if err != nil {
		return err
	}
	if authn == nil {
		slog.Warn("orders are open: AUTH_OIDC_ISSUER is not set")
	}
	prPoll, err := envDuration("PR_POLL_INTERVAL", time.Minute)
	if err != nil {
		return err
	}
	livePoll, err := envDuration("LIVE_POLL_INTERVAL", 30*time.Second)
	if err != nil {
		return err
	}
	readyPoll, err := envDuration("READY_POLL_INTERVAL", 5*time.Minute)
	if err != nil {
		return err
	}

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return err
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return err
	}
	restCfg, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("kubernetes: %w", err)
	}
	mgr, err := ctrl.NewManager(restCfg, ctrl.Options{
		Scheme:                  scheme,
		Metrics:                 metricsserver.Options{BindAddress: env("METRICS_ADDR", ":8081")},
		HealthProbeBindAddress:  env("PROBE_ADDR", ":8082"),
		LeaderElection:          envBool("LEADER_ELECT"),
		LeaderElectionID:        "machinery-order-service.order.machinery.stuttgart-things.com",
		LeaderElectionNamespace: ns,
		Controller:              controllerOptions,
		Cache: cache.Options{ByObject: map[client.Object]cache.ByObject{
			&v1alpha1.Order{}:   {Namespaces: map[string]cache.Config{ns: {}}},
			&v1alpha1.Message{}: {Namespaces: map[string]cache.Config{ns: {}}},
		}},
	})
	if err != nil {
		return fmt.Errorf("manager: %w", err)
	}
	dialer := &machinery.GRPCDialer{}
	defer dialer.Close()
	if err := (&controller.OrderReconciler{
		Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(),
		Renderer: renderer, Git: git, Repo: git, Machinery: dialer, Namespace: ns,
		PRPoll: prPoll, LivePoll: livePoll, ReadyPoll: readyPoll,
		// #72: per cluster spec.notifications.homerun, else this one
		Notify:    notify.HTTP{},
		Homerun:   notify.Target{URL: os.Getenv("HOMERUN_URL"), Token: strings.TrimSpace(os.Getenv("HOMERUN_AUTH_TOKEN"))},
		PublicURL: os.Getenv("PUBLIC_URL"),
	}).SetupWithManager(mgr); err != nil {
		return err
	}
	if err := (&controller.ClusterReconciler{
		Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Machinery: dialer, Namespace: ns,
	}).SetupWithManager(mgr); err != nil {
		return err
	}
	_ = mgr.AddHealthzCheck("ping", healthz.Ping)
	_ = mgr.AddReadyzCheck("ping", healthz.Ping)

	hub := api.NewHub()
	inf, err := mgr.GetCache().GetInformer(ctx, &v1alpha1.Order{})
	if err != nil {
		return err
	}
	if _, err := inf.AddEventHandler(hub); err != nil {
		return err
	}

	basePath := strings.TrimRight(os.Getenv("BASE_PATH"), "/")
	srv := &api.Server{
		Client: mgr.GetClient(), Namespace: ns, Auth: authn, Renderer: renderer, Hub: hub, BasePath: basePath, Git: git,
		Machinery: dialer, APIReader: mgr.GetAPIReader(),
		// the catalog reads the service's claim-machinery-api only (#51)
		Templates: renderer,
		Ready:     func() bool { return inf.HasSynced() },
		// besides the admins, who see the platform-facing usage parts (#81)
		PlatformRoles: splitList(os.Getenv("USAGE_PLATFORM_ROLES")),
	}
	srv.Extra = (&web.UI{API: srv, BasePath: basePath}).Register
	if err := mgr.Add(apiRunnable{srv: &http.Server{
		Addr: ":" + env("PORT", "8080"), Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second,
	}}); err != nil {
		return err
	}
	if err := mgr.Add(grpcRunnable{srv: grpcapi.New(srv), addr: ":" + env("GRPC_PORT", "9090")}); err != nil {
		return err
	}
	slog.Info("starting", "namespace", ns, "claimAPI", renderer.BaseURL, "github", apiURL, "basePath", basePath, "auth", authn != nil)
	return mgr.Start(ctx)
}

// splitList splits a comma list, trimmed, without empty entries.
func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
