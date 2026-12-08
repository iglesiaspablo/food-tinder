package config

import (
	"strings"
	"testing"
	"time"
)

// setEnv sets every variable Load reads, so tests don't depend on the caller's shell.
func setEnv(t *testing.T, uri, db, port, timeout string) {
	t.Helper()
	t.Setenv("MONGO_URI", uri)
	t.Setenv("MONGO_DB", db)
	t.Setenv("PORT", port)
	t.Setenv("DB_TIMEOUT", timeout)
	t.Setenv("FOODJI_MACHINE_URL", "")
	t.Setenv("CATALOG_TTL", "")
}

func TestLoad_Defaults(t *testing.T) {
	setEnv(t, "mongodb://localhost:27017", "", "", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := Config{
		MongoURI:         "mongodb://localhost:27017",
		MongoDatabase:    "foodtinder",
		Port:             "8080",
		DBTimeout:        5 * time.Second,
		FoodjiMachineURL: "https://amperoid.tenants.foodji.io/machines/4bf115ee-303a-4089-a3ea-f6e7aae0ab94",
		CatalogTTL:       15 * time.Minute,
	}
	if cfg != want {
		t.Errorf("Load() = %+v, want %+v", cfg, want)
	}
}

func TestLoad_Overrides(t *testing.T) {
	setEnv(t, "mongodb://db:27017", "other", "9000", "2s")
	t.Setenv("FOODJI_MACHINE_URL", "http://machine.test/m")
	t.Setenv("CATALOG_TTL", "30m")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := Config{
		MongoURI:         "mongodb://db:27017",
		MongoDatabase:    "other",
		Port:             "9000",
		DBTimeout:        2 * time.Second,
		FoodjiMachineURL: "http://machine.test/m",
		CatalogTTL:       30 * time.Minute,
	}
	if cfg != want {
		t.Errorf("Load() = %+v, want %+v", cfg, want)
	}
}

func TestLoad_Errors(t *testing.T) {
	tests := []struct {
		name    string
		uri     string
		timeout string
		ttl     string
		wantErr string
	}{
		{"missing uri", "", "", "", "MONGO_URI is required"},
		{"unparsable timeout", "mongodb://x", "soon", "", "DB_TIMEOUT"},
		{"zero timeout", "mongodb://x", "0s", "", "DB_TIMEOUT"},
		{"unparsable ttl", "mongodb://x", "", "later", "CATALOG_TTL"},
		{"negative ttl", "mongodb://x", "", "-1m", "CATALOG_TTL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setEnv(t, tt.uri, "", "", tt.timeout)
			t.Setenv("CATALOG_TTL", tt.ttl)

			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Load() error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}
