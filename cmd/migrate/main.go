package main

import (
	"context"
	"errors"
	"flag"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"github.com/odiseo0/magatzem-api/internal/platform/config"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/migrations"
)

func main() {
	dir := flag.String("dir", "", "optional directory overriding embedded SQL migrations")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg, err := config.LoadDatabase()
	if err != nil {
		logger.Error("load database config", slog.String("error", err.Error()))
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pool, err := db.NewPool(ctx, cfg.DatabaseURL, cfg.DBMaxConns, cfg.DBMinConns)
	if err != nil {
		logger.Error("connect database", slog.String("error", err.Error()))
		os.Exit(1)
	}
	defer pool.Close()

	var fsys fs.FS = migrations.FS
	if *dir != "" {
		info, statErr := os.Stat(*dir)
		switch {
		case statErr == nil && info.IsDir():
			fsys = os.DirFS(*dir)
		case errors.Is(statErr, os.ErrNotExist):
			logger.Error("migrations directory not found", slog.String("dir", *dir))
			os.Exit(1)
		case statErr != nil:
			logger.Error("inspect migrations directory", slog.String("dir", *dir), slog.String("error", statErr.Error()))
			os.Exit(1)
		default:
			logger.Error("migrations path is not a directory", slog.String("dir", *dir))
			os.Exit(1)
		}
	}

	applied, err := db.Migrate(ctx, pool, fsys)
	if err != nil {
		logger.Error("apply migrations", slog.String("error", err.Error()))
		os.Exit(1)
	}

	logger.Info("migrations complete", slog.Int("applied_count", len(applied)), slog.Any("applied", applied))
}
