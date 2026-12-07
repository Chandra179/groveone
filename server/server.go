package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"groveone/server/config"
	"groveone/server/internal/checkout"
	"groveone/server/internal/example"
	"groveone/server/internal/inventory"
	"groveone/server/internal/order"
	"groveone/server/logger"
	"groveone/server/middleware"
	"groveone/server/router"
	"groveone/server/store"
)

// RunHttpServer starts the configured HTTP server and blocks until it receives
// a termination signal or the server fails.
func RunHttpServer() {
	if err := runHTTPServer(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func runHTTPServer() error {
	appEnvironment := strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENVIRONMENT")))
	if appEnvironment == "" {
		appEnvironment = "dev"
	}

	configPath := filepath.Join("server", "config", "config_"+appEnvironment+".yaml")
	cfg, err := config.Load(configPath)
	if err != nil {
		return fmt.Errorf("load config %q: %w", configPath, err)
	}

	log, err := logger.NewLogger(
		appEnvironment,
		cfg.Logger.Level,
		cfg.Logger.SamplingInitial,
		cfg.Logger.SamplingThereafter,
	)
	if err != nil {
		return fmt.Errorf("create logger: %w", err)
	}
	defer func() { _ = log.Sync() }()

	inventoryDB, err := store.NewPostgres(context.Background(), cfg.Postgres.DSN)
	if err != nil {
		return fmt.Errorf("open Inventory database: %w", err)
	}
	defer func() { _ = inventoryDB.Close() }()

	orderDB, err := store.NewPostgres(context.Background(), cfg.Postgres.OrderDSN)
	if err != nil {
		return fmt.Errorf("open Orders database: %w", err)
	}
	defer func() { _ = orderDB.Close() }()

	badgerDB, err := store.NewBadger(cfg.Badger.Dir)
	if err != nil {
		return err
	}
	defer func() { _ = badgerDB.Close() }()

	exampleDeps := example.NewDependencies(&example.DependenciesConfig{
		Logger: log,
		DB:     inventoryDB,
	})
	inventoryDeps := inventory.NewDependencies(&inventory.DependenciesConfig{DB: inventoryDB})
	orderDeps := order.NewDependencies(&order.DependenciesConfig{
		DB:            orderDB,
		Inventory:     inventoryDeps,
		WebhookSecret: os.Getenv("PAYMENT_WEBHOOK_SECRET"),
	})
	checkoutDeps := checkout.NewDependencies(&checkout.DependenciesConfig{
		DB:        inventoryDB,
		Inventory: inventoryDeps,
		Orders:    orderDeps,
	})
	middlewareDeps := middleware.NewDependencies(log)

	engine := router.NewDependencies(&router.DependenciesConfig{
		Logger:           log,
		RequestLog:       middlewareDeps.RequestLog(cfg.Middleware.RequestLog),
		RequestBodyLimit: middleware.RequestBodyLimit(cfg.HTTP.MaxBodySizeInBytes),
		Readiness:        readinessHandler(inventoryDB, orderDB, badgerDB),
		Example:          exampleDeps.HandleExample,
		CheckoutAuth:     middleware.CheckoutGateway(os.Getenv("CHECKOUT_GATEWAY_TOKEN")),
		Checkout:         checkoutDeps.HandleStartCheckout,
		FlashSale:        checkoutDeps.HandleStartFlashSaleCheckout,
		CheckoutStatus:   checkoutDeps.HandleCheckoutStatus,
		PaymentWebhook:   orderDeps.HandlePaymentWebhook,
	}).New()

	httpServer := &http.Server{
		Addr:         listenAddress(cfg.HTTP.Port),
		Handler:      engine,
		ReadTimeout:  seconds(cfg.HTTP.ReadTimeoutInSec),
		WriteTimeout: seconds(cfg.HTTP.WriteTimeoutInSec),
		IdleTimeout:  seconds(cfg.HTTP.IdleTimeoutInSec),
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	workersDone := make(chan struct{})
	workers := &backgroundWorkers{
		logger:              log,
		inventory:           inventoryDeps,
		orders:              orderDeps,
		reconcileInterval:   seconds(cfg.Reconciliation.IntervalInSec),
		stuckOrderThreshold: seconds(cfg.Reconciliation.StuckOrderThresholdInSec),
	}
	go func() {
		defer close(workersDone)
		workers.Run(ctx)
	}()

	serverErr := make(chan error, 1)
	go func() {
		serverErr <- httpServer.ListenAndServe()
	}()

	var serveErr error
	select {
	case err := <-serverErr:
		serveErr = err
		stop()
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(
		context.Background(),
		seconds(cfg.HTTP.ShutdownTimeoutInSec),
	)
	defer cancel()
	shutdownErr := httpServer.Shutdown(shutdownCtx)
	var workerShutdownErr error
	select {
	case <-workersDone:
	case <-shutdownCtx.Done():
		workerShutdownErr = fmt.Errorf("stop background workers: %w", shutdownCtx.Err())
	}
	if shutdownErr != nil {
		return fmt.Errorf("shutdown HTTP server: %w", shutdownErr)
	}
	if workerShutdownErr != nil {
		return workerShutdownErr
	}
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return fmt.Errorf("serve HTTP: %w", serveErr)
	}
	return nil
}

type readinessStore interface {
	IsClosed() bool
}

// readinessHandler reports whether this instance can serve checkout. The Order
// Database is not required to accept a checkout: the Inventory Database and its
// outbox are enough. While the Order Database is unavailable the instance
// reports degraded instead of removing itself from service.
func readinessHandler(inventoryDB, orderDB *sql.DB, badgerDB readinessStore) gin.HandlerFunc {
	return func(c *gin.Context) {
		if inventoryDB.PingContext(c.Request.Context()) != nil || badgerDB.IsClosed() {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "not_ready"})
			return
		}
		if orderDB.PingContext(c.Request.Context()) != nil {
			c.JSON(http.StatusOK, gin.H{
				"status":         "degraded",
				"order_database": "unavailable",
			})
			return
		}

		c.JSON(http.StatusOK, gin.H{"status": "ready"})
	}
}

func listenAddress(port string) string {
	port = strings.TrimSpace(port)
	if strings.Contains(port, ":") {
		return port
	}
	return ":" + port
}

func seconds(value int) time.Duration {
	return time.Duration(value) * time.Second
}
