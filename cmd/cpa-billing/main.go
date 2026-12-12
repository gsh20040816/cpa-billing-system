package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gsh20040816/cpa-billing-system/internal/bot"
	"github.com/gsh20040816/cpa-billing-system/internal/config"
	"github.com/gsh20040816/cpa-billing-system/internal/db"
	"github.com/gsh20040816/cpa-billing-system/internal/migrate"
	"github.com/gsh20040816/cpa-billing-system/internal/service"
	"github.com/gsh20040816/cpa-billing-system/internal/web"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}

	cmd := strings.ToLower(os.Args[1])
	args := os.Args[2:]

	var err error
	switch cmd {
	case "run":
		err = cmdRun(args)
	case "serve":
		err = cmdServe(args)
	case "worker":
		err = cmdWorker(args)
	case "bot":
		err = cmdBot()
	case "init":
		err = cmdInit()
	case "sync":
		err = cmdSync(args)
	case "sync-keys":
		err = cmdSyncKeys()
	case "sync-prices":
		err = cmdSyncPrices(args)
	case "preview":
		err = cmdPreview(args)
	case "close-cycle":
		err = cmdCloseCycle(args)
	case "reconcile":
		err = cmdReconcile()
	case "migrate-v1":
		err = cmdMigrateV1(args)
	case "verify-migration":
		err = cmdVerifyMigration(args)
	case "help", "-h", "--help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", cmd)
		printUsage()
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`cpa-billing — lightweight Go billing, web, sync & Telegram bot service

Commands:
  run [--host 0.0.0.0] [--port 8080] [--batch 2000]   Run web + sync worker + TG bot in one process
  serve [--host 0.0.0.0] [--port 8080]                Run web API/UI server only
  worker [--batch 2000]                               Run sync worker loop only
  bot                                                 Run Telegram bot only
  init                                                Initialize SQLite schema & defaults
  sync [--batch 2000]                                 Run one-shot CPAMP event sync
  sync-keys                                           Sync CPA managed API keys into billing DB
  sync-prices [--name NAME] [--reason REASON]         Sync model prices from CPAMP
  preview <cycle>                                     Materialize cycle preview snapshot
  close-cycle <cycle> [--confirm-waiver]              Finalize and freeze billing cycle
  reconcile                                           Print reconciliation JSON
  migrate-v1 <old_sqlite> <new_sqlite>                Offline migrate v1 billing.sqlite -> compact v2 DB
  verify-migration <old_sqlite> <new_sqlite>          Verify cycle & user exact parity after migration`)
}

func openService(requireSecrets bool) (*service.Service, func(), error) {
	settings, err := config.FromEnv(requireSecrets)
	if err != nil {
		return nil, nil, err
	}
	conn, err := db.OpenBillingDB(settings.DatabasePath)
	if err != nil {
		return nil, nil, err
	}
	if err := db.InitSchema(conn); err != nil {
		conn.Close()
		return nil, nil, err
	}
	svc := service.New(settings, conn)
	if err := svc.Bootstrap(); err != nil {
		conn.Close()
		return nil, nil, err
	}
	return svc, func() { _ = conn.Close() }, nil
}

func cmdInit() error {
	svc, closeDB, err := openService(false)
	if err != nil {
		return err
	}
	defer closeDB()
	log.Printf("initialized billing database at %s", svc.Settings.DatabasePath)
	return nil
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	host := fs.String("host", "0.0.0.0", "HTTP listen host")
	port := fs.Int("port", 8080, "HTTP listen port")
	batch := fs.Int("batch", 2000, "CPAMP sync batch size")
	if err := fs.Parse(args); err != nil {
		return err
	}

	svc, closeDB, err := openService(true)
	if err != nil {
		return err
	}
	defer closeDB()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", *host, *port),
		Handler:           web.NewServer(svc).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 1)

	wg.Add(1)
	go func() {
		defer wg.Done()
		runWorkerLoop(ctx, svc, *batch)
	}()

	if strings.TrimSpace(svc.Settings.TelegramToken) != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bot.New(svc, nil).Run(ctx)
		}()
	} else {
		log.Printf("TG_BOT_TOKEN not set; running without Telegram bot")
	}

	go func() {
		log.Printf("listening on http://%s (db=%s)", srv.Addr, svc.Settings.DatabasePath)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-errCh:
		stop()
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
	wg.Wait()
	return serveErr
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	host := fs.String("host", "0.0.0.0", "HTTP listen host")
	port := fs.Int("port", 8080, "HTTP listen port")
	if err := fs.Parse(args); err != nil {
		return err
	}
	svc, closeDB, err := openService(true)
	if err != nil {
		return err
	}
	defer closeDB()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", *host, *port),
		Handler:           web.NewServer(svc).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	log.Printf("serving web on http://%s", srv.Addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func cmdWorker(args []string) error {
	fs := flag.NewFlagSet("worker", flag.ContinueOnError)
	batch := fs.Int("batch", 2000, "CPAMP sync batch size")
	if err := fs.Parse(args); err != nil {
		return err
	}
	svc, closeDB, err := openService(true)
	if err != nil {
		return err
	}
	defer closeDB()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runWorkerLoop(ctx, svc, *batch)
	return nil
}

func runWorkerLoop(ctx context.Context, svc *service.Service, batch int) {
	interval := time.Duration(svc.Settings.WorkerIntervalSeconds * float64(time.Second))
	if interval < time.Second {
		interval = 10 * time.Second
	}
	lastKeySync := time.Time{}

	tick := func() {
		for {
			if ctx.Err() != nil {
				return
			}
			n, err := svc.SyncCPAMP(batch)
			if err != nil {
				log.Printf("worker SyncCPAMP warning: %v", err)
				break
			}
			if n < batch {
				break
			}
		}
		if time.Since(lastKeySync) >= 60*time.Second {
			if _, err := svc.SyncCPAKeys(); err != nil {
				log.Printf("worker SyncCPAKeys warning: %v", err)
			}
			go func() {
				_, _ = svc.AccountsSnapshot(false)
			}()
			lastKeySync = time.Now()
		}
	}

	tick()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tick()
		}
	}
}

func cmdBot() error {
	svc, closeDB, err := openService(true)
	if err != nil {
		return err
	}
	defer closeDB()
	if strings.TrimSpace(svc.Settings.TelegramToken) == "" {
		return fmt.Errorf("TG_BOT_TOKEN is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	bot.New(svc, nil).Run(ctx)
	return nil
}

func cmdSync(args []string) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	batch := fs.Int("batch", 2000, "CPAMP sync batch size")
	if err := fs.Parse(args); err != nil {
		return err
	}
	svc, closeDB, err := openService(false)
	if err != nil {
		return err
	}
	defer closeDB()
	total := 0
	for {
		n, err := svc.SyncCPAMP(*batch)
		if err != nil {
			return err
		}
		total += n
		if n < *batch {
			break
		}
	}
	return printJSON(map[string]any{"synced_events": total})
}

func cmdSyncKeys() error {
	svc, closeDB, err := openService(true)
	if err != nil {
		return err
	}
	defer closeDB()
	res, err := svc.SyncCPAKeys()
	if err != nil {
		return err
	}
	return printJSON(res)
}

func cmdSyncPrices(args []string) error {
	fs := flag.NewFlagSet("sync-prices", flag.ContinueOnError)
	name := fs.String("name", "", "pricing version name")
	reason := fs.String("reason", "cli sync", "sync reason")
	if err := fs.Parse(args); err != nil {
		return err
	}
	svc, closeDB, err := openService(true)
	if err != nil {
		return err
	}
	defer closeDB()
	res, err := svc.SyncUpstreamPrices(*name, "cli", "admin", *reason)
	if err != nil {
		return err
	}
	return printJSON(res)
}

func cmdPreview(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: preview <cycle>")
	}
	svc, closeDB, err := openService(false)
	if err != nil {
		return err
	}
	defer closeDB()
	if err := svc.PreviewCycle(args[0]); err != nil {
		return err
	}
	return printJSON(map[string]any{"ok": true, "cycle": args[0], "status": "preview"})
}

func cmdCloseCycle(args []string) error {
	fs := flag.NewFlagSet("close-cycle", flag.ContinueOnError)
	confirmWaiver := fs.Bool("confirm-waiver", false, "confirm waiver when unpriced events remain")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 1 {
		return fmt.Errorf("usage: close-cycle <cycle> [--confirm-waiver]")
	}
	svc, closeDB, err := openService(false)
	if err != nil {
		return err
	}
	defer closeDB()
	if err := svc.CloseCycle(rest[0], nil, *confirmWaiver, "cli"); err != nil {
		return err
	}
	return printJSON(map[string]any{"ok": true, "cycle": rest[0], "status": "closed"})
}

func cmdReconcile() error {
	svc, closeDB, err := openService(false)
	if err != nil {
		return err
	}
	defer closeDB()
	res, err := svc.Reconciliation()
	if err != nil {
		return err
	}
	return printJSON(res)
}

func cmdMigrateV1(args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: migrate-v1 <old_sqlite> <new_sqlite>")
	}
	rep, err := migrate.MigrateV1(args[0], args[1])
	if err != nil {
		return err
	}
	return printJSON(rep)
}

func cmdVerifyMigration(args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: verify-migration <old_sqlite> <new_sqlite>")
	}
	settings, err := config.FromEnv(false)
	if err != nil {
		return err
	}
	rep, err := migrate.VerifyMigration(args[0], args[1], settings)
	if err != nil {
		return err
	}
	if err := printJSON(rep); err != nil {
		return err
	}
	if !rep.OK {
		return fmt.Errorf("migration verification failed (%d top-level error(s))", len(rep.Errors))
	}
	return nil
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
