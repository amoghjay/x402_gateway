// Command x402-controller reconciles PaymentPolicy objects (api/v1alpha1) into the
// objects the data plane reads: one EnvoyExtensionPolicy per priced route, the
// ReferenceGrant that lets those policies reach the filter's Service, and the
// price-table ConfigMap the filter watches (internal/controller).
//
// It runs one replica with leader election on, so a rolling update, where two pods
// overlap for a moment, never has two writers. Liveness and readiness are plain HTTP on
// the health address. The filter does not depend on this process: if it is down, the
// last price table and the existing EnvoyExtensionPolicies keep working as they are.
//
// A PaymentPolicy with rules (spec.rules) is compiled into a policy document, stored beside
// the price table. The leader also fetches the Web Bot Auth key directories of the signature
// agents those rules name; that is the controller's only outbound call.
//
// `x402-controller compile` does the same without a cluster: it compiles a PaymentPolicy
// manifest into the files a filter reads with -prices-dir (compile.go).
package main

import (
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/amoghjay/x402_gateway/api/v1alpha1"
	"github.com/amoghjay/x402_gateway/internal/buildinfo"
	"github.com/amoghjay/x402_gateway/internal/chain"
	"github.com/amoghjay/x402_gateway/internal/controller"
	"github.com/amoghjay/x402_gateway/internal/metrics"
)

func main() {
	version := flag.Bool("version", false, "print the version and exit")
	healthAddr := flag.String("health-addr", ":8081", "HTTP address for /healthz and /readyz")
	metricsAddr := flag.String("metrics-addr", "0", "HTTP address for Prometheus metrics (0 disables)")
	leaderElect := flag.Bool("leader-elect", true, "hold a Lease so only one replica writes")
	pricesNamespace := flag.String("prices-namespace", os.Getenv("POD_NAMESPACE"), "namespace of the price-table ConfigMap, the ReferenceGrant and the Lease (default $POD_NAMESPACE)")
	pricesName := flag.String("prices-configmap", "x402-prices", "name of the price-table ConfigMap the filter watches")
	grantName := flag.String("reference-grant", "extension-policies-to-filter", "name of the ReferenceGrant written next to the filter's Service")
	filterNamespace := flag.String("filter-namespace", "", "namespace of the filter's Service (default: the prices namespace)")
	filterName := flag.String("filter-service", "x402-filter", "name of the filter's Service")
	filterPort := flag.Int64("filter-port", 9002, "ext_proc port of the filter's Service")
	networks := flag.String("networks", chain.BaseSepolia.Name, "comma-separated networks a policy may charge on")
	debug := flag.Bool("debug", false, "debug logging")
	if len(os.Args) > 1 && os.Args[1] == "compile" {
		os.Exit(runCompile(os.Args[2:], os.Stdout, os.Stderr))
	}
	flag.Parse()

	if *version {
		fmt.Println(buildinfo.Version)
		return
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})).With("version", buildinfo.Version)
	// controller-runtime logs through logr; route it to the same JSON stream.
	ctrl.SetLogger(logr.FromSlogHandler(log.Handler()))

	if err := run(log, *healthAddr, *metricsAddr, *leaderElect, *pricesNamespace, *pricesName, *grantName, *filterNamespace, *filterName, *filterPort, *networks); err != nil {
		log.Error("exit", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger, healthAddr, metricsAddr string, leaderElect bool, pricesNamespace, pricesName, grantName, filterNamespace, filterName string, filterPort int64, networks string) error {
	if pricesNamespace == "" {
		return fmt.Errorf("-prices-namespace is empty and POD_NAMESPACE is unset")
	}
	if filterNamespace == "" {
		filterNamespace = pricesNamespace
	}
	profiles, err := parseNetworks(networks)
	if err != nil {
		return err
	}

	// controller-runtime serves its own registry (reconciles, errors, work queue); ours adds
	// the build to it.
	ctrlmetrics.Registry.MustRegister(metrics.BuildInfo)
	metrics.SetBuildInfo(buildinfo.Version, "controller")

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return err
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return err
	}

	cfg, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("kubeconfig: %w", err)
	}
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                  scheme,
		LeaderElection:          leaderElect,
		LeaderElectionID:        "x402-controller",
		LeaderElectionNamespace: pricesNamespace,
		HealthProbeBindAddress:  healthAddr,
		Metrics:                 metricsserver.Options{BindAddress: metricsAddr},
	})
	if err != nil {
		return fmt.Errorf("manager: %w", err)
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return err
	}

	// The key directories of the signature agents that policy rules name.
	directories := controller.NewDirectories()
	directories.UserAgent = "x402-controller/" + buildinfo.Version
	directories.Log = log

	r := &controller.Reconciler{
		Client:          mgr.GetClient(),
		Scheme:          mgr.GetScheme(),
		Log:             log,
		Filter:          controller.Backend{Namespace: filterNamespace, Name: filterName, Port: filterPort},
		PricesNamespace: pricesNamespace,
		PricesName:      pricesName,
		GrantName:       grantName,
		Networks:        profiles,
		Directories:     directories,
	}
	if err := r.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("controller: %w", err)
	}

	log.Info("starting", "prices", pricesNamespace+"/"+pricesName, "filter", filterNamespace+"/"+filterName, "networks", networks, "leaderElection", leaderElect)
	return mgr.Start(ctrl.SetupSignalHandler())
}

// parseNetworks reads a comma-separated list of network names.
func parseNetworks(names string) ([]chain.Profile, error) {
	var profiles []chain.Profile
	for _, n := range strings.Split(names, ",") {
		p, err := chain.Lookup(strings.TrimSpace(n))
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, p)
	}
	return profiles, nil
}
