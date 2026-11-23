package storage

import (
	"database/sql"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"runtime"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/joho/godotenv"
	_ "github.com/lib/pq"
)

func InitDB() *sql.DB {
	if _, file, _, ok := runtime.Caller(0); ok {
		repoRoot := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
		envPath := filepath.Join(repoRoot, ".env")
		if err := godotenv.Load(envPath); err != nil {
			log.Println("No .env file found, falling back to system environment variables")
		} else {
			log.Printf("Loaded environment from %s", envPath)
		}
	} else if err := godotenv.Load(".env"); err != nil {
		log.Println("No .env file found, falling back to system environment variables")
	}

	dsn := fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable",
		os.Getenv("DB_USER"), os.Getenv("DB_PASSWORD"),
		os.Getenv("DB_HOST"), os.Getenv("DB_PORT"), os.Getenv("DB_NAME"))

	db, err := OpenWithMigrations(dsn)
	if err != nil {
		log.Fatalf("Database setup failed: %v", err)
	}
	return db
}

// OpenWithMigrations connects to dsn, runs all pending migrations, and
// returns the handle. Tests use it to give each Raft node its own database.
func OpenWithMigrations(dsn string) (*sql.DB, error) {
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, fmt.Errorf("could not connect to database: %w", err)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("database unreachable: %w", err)
	}
	fmt.Println("Successfully connected to PostgreSQL!")

	driver, err := postgres.WithInstance(db, &postgres.Config{})
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("could not create migration driver: %w", err)
	}

	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		db.Close()
		return nil, fmt.Errorf("could not locate migrations directory")
	}
	migrationsDir := filepath.Join(filepath.Dir(sourceFile), "migrations")
	sourceURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(migrationsDir)}).String()

	m, err := migrate.NewWithDatabaseInstance(sourceURL, "postgres", driver)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("migration initialization failed: %w", err)
	}
	if err := m.Up(); err != nil && err != migrate.ErrNoChange {
		db.Close()
		return nil, fmt.Errorf("failed to run migrations: %w", err)
	}

	fmt.Println("Database schemas are up to date.")
	return db, nil
}