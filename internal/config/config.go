// Package config loads settings from environment variables, read the same way
// by the local server and the Lambda function.
package config

import (
	"errors"
	"fmt"
	"os"
	"time"
)

type Config struct {
	MongoURI      string
	MongoDatabase string
	Port          string
	// Keep DBTimeout below the Lambda timeout so slow calls return JSON errors.
	DBTimeout time.Duration
	// FoodjiMachineURL lists the products that can be voted on.
	FoodjiMachineURL string
	// CatalogTTL is how long the machine's product list is reused.
	CatalogTTL time.Duration
}

// Load treats empty variables as unset.
func Load() (Config, error) {
	cfg := Config{
		MongoURI:      os.Getenv("MONGO_URI"),
		MongoDatabase: getenv("MONGO_DB", "foodtinder"),
		Port:          getenv("PORT", "8080"),
		DBTimeout:     5 * time.Second,
		FoodjiMachineURL: getenv("FOODJI_MACHINE_URL",
			"https://amperoid.tenants.foodji.io/machines/4bf115ee-303a-4089-a3ea-f6e7aae0ab94"),
		CatalogTTL: 15 * time.Minute,
	}
	if cfg.MongoURI == "" {
		return Config{}, errors.New("config: MONGO_URI is required")
	}
	var err error
	if cfg.DBTimeout, err = durationEnv("DB_TIMEOUT", cfg.DBTimeout); err != nil {
		return Config{}, err
	}
	if cfg.CatalogTTL, err = durationEnv("CATALOG_TTL", cfg.CatalogTTL); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// durationEnv parses key as a positive duration, or returns fallback if unset.
func durationEnv(key string, fallback time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("config: invalid %s %q: %w", key, v, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("config: %s must be positive, got %q", key, v)
	}
	return d, nil
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
