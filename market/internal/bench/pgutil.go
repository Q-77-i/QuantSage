package bench

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func adminConnect(ctx context.Context, adminDSN string) (*pgxpool.Pool, error) {
	pool, err := benchPool(ctx, adminDSN)
	if err != nil {
		return nil, fmt.Errorf("connect admin database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping admin database: %w", err)
	}
	return pool, nil
}

// createTempDatabase creates a fresh database on the admin server and returns
// its name and connection URL (same credentials / query as adminDSN).
func createTempDatabase(ctx context.Context, adminPool *pgxpool.Pool, adminDSN, prefix string) (string, string, error) {
	u, err := url.Parse(adminDSN)
	if err != nil {
		return "", "", fmt.Errorf("parse admin dsn: %w", err)
	}
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return "", "", fmt.Errorf("admin dsn must be postgres:// or postgresql://")
	}
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", "", err
	}
	dbName := fmt.Sprintf("%s%s_%s", prefix, time.Now().UTC().Format("20060102150405"), hex.EncodeToString(suffix[:]))
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{dbName}.Sanitize()); err != nil {
		return "", "", fmt.Errorf("create database: %w", err)
	}
	u2 := *u
	u2.Path = "/" + dbName
	return dbName, u2.String(), nil
}

func dropTempDatabase(ctx context.Context, adminPool *pgxpool.Pool, dbName string) error {
	if !strings.HasPrefix(dbName, "qs_market_bench_") && !strings.HasPrefix(dbName, "qs_market_replay_") {
		return fmt.Errorf("refusing to drop database %q: unexpected prefix", dbName)
	}
	_, err := adminPool.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{dbName}.Sanitize()+" WITH (FORCE)")
	return err
}
