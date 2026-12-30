package media

// Coverage tests for config.go error paths and LoadConfigFromEnv.

import (
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
)

func TestCovmediaBuildEndpointsValidationErrors(t *testing.T) {
	tests := []struct {
		name    string
		defs    []config.MediaEndpointConfig
		env     map[string]string
		wantErr string
	}{
		{
			name:    "empty id",
			defs:    []config.MediaEndpointConfig{{ID: "", Bucket: "b", Endpoint: "https://e.example.com"}},
			wantErr: "id is required",
		},
		{
			name: "duplicate id",
			defs: []config.MediaEndpointConfig{
				{ID: "dup", Bucket: "b", Endpoint: "https://e.example.com"},
				{ID: "dup", Bucket: "b2", Endpoint: "https://e2.example.com"},
			},
			env: map[string]string{
				"MEDIA_S3_DUP_ACCESS_KEY_ID":     "ak",
				"MEDIA_S3_DUP_SECRET_ACCESS_KEY": "sk",
			},
			wantErr: `duplicate id "dup"`,
		},
		{
			name:    "missing bucket",
			defs:    []config.MediaEndpointConfig{{ID: "ep", Bucket: "", Endpoint: "https://e.example.com"}},
			wantErr: "bucket is required",
		},
		{
			name:    "missing endpoint",
			defs:    []config.MediaEndpointConfig{{ID: "ep", Bucket: "b", Endpoint: ""}},
			wantErr: "endpoint is required",
		},
		{
			name:    "missing access key env",
			defs:    []config.MediaEndpointConfig{{ID: "ep", Bucket: "b", Endpoint: "https://e.example.com"}},
			wantErr: "MEDIA_S3_EP_ACCESS_KEY_ID is required",
		},
		{
			name: "missing secret env",
			defs: []config.MediaEndpointConfig{{ID: "ep", Bucket: "b", Endpoint: "https://e.example.com"}},
			env: map[string]string{
				"MEDIA_S3_EP_ACCESS_KEY_ID": "ak",
			},
			wantErr: "MEDIA_S3_EP_SECRET_ACCESS_KEY is required",
		},
		{
			name:    "plaintext http non-loopback (L-19)",
			defs:    []config.MediaEndpointConfig{{ID: "ep", Bucket: "b", Endpoint: "http://s3.example.com"}},
			env: map[string]string{
				"MEDIA_S3_EP_ACCESS_KEY_ID":     "ak",
				"MEDIA_S3_EP_SECRET_ACCESS_KEY": "sk",
			},
			wantErr: "plaintext http",
		},
		{
			name:    "loopback http allowed (L-19 opt-out)",
			defs:    []config.MediaEndpointConfig{{ID: "ep", Bucket: "b", Endpoint: "http://127.0.0.1:9000"}},
			env: map[string]string{
				"MEDIA_S3_EP_ACCESS_KEY_ID":     "ak",
				"MEDIA_S3_EP_SECRET_ACCESS_KEY": "sk",
			},
			wantErr: "", // must NOT error
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config.Reset()
			t.Cleanup(config.Reset)
			config.Get().Media.Endpoints = tt.defs
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			_, err := BuildEndpoints()
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("err = %v, want no error", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("err = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestCovmediaBuildEndpointsUppercasesEnvKey(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	// A lowercase endpoint ID resolves its credentials from the UPPERCASED
	// environment variable name.
	config.Get().Media.Endpoints = []config.MediaEndpointConfig{
		{ID: "myep", Bucket: "b", Region: "eu-central-1", Endpoint: "https://s3.example"},
	}
	t.Setenv("MEDIA_S3_MYEP_ACCESS_KEY_ID", "ak-lower")
	t.Setenv("MEDIA_S3_MYEP_SECRET_ACCESS_KEY", "sk-lower")

	eps, err := BuildEndpoints()
	if err != nil {
		t.Fatalf("BuildEndpoints: %v", err)
	}
	if len(eps) != 1 {
		t.Fatalf("got %d endpoints, want 1", len(eps))
	}
	if eps[0].AccessKeyID != "ak-lower" || eps[0].SecretAccessKey != "sk-lower" {
		t.Errorf("keys = %+v", eps[0])
	}
	if eps[0].Region != "eu-central-1" {
		t.Errorf("region = %q", eps[0].Region)
	}
}

func TestCovmediaLoadConfigFromEnv(t *testing.T) {
	t.Run("missing cache dir", func(t *testing.T) {
		config.Reset()
		t.Cleanup(config.Reset)
		_, err := LoadConfigFromEnv()
		if err == nil || !strings.Contains(err.Error(), "media.cache_dir is not set") {
			t.Errorf("err = %v, want cache_dir error", err)
		}
	})

	t.Run("endpoints error propagates", func(t *testing.T) {
		config.Reset()
		t.Cleanup(config.Reset)
		config.Get().Media.CacheDir = "/tmp/media-cache"
		// No endpoints configured: BuildEndpoints error must propagate.
		_, err := LoadConfigFromEnv()
		if err == nil || !strings.Contains(err.Error(), "media.endpoints is not set") {
			t.Errorf("err = %v, want endpoints error", err)
		}
	})

	t.Run("success", func(t *testing.T) {
		config.Reset()
		t.Cleanup(config.Reset)
		config.Get().Media.CacheDir = "/tmp/media-cache"
		config.Get().Media.Endpoints = []config.MediaEndpointConfig{
			{ID: "primary", Bucket: "b1", Region: "eu", Endpoint: "https://s3.example", ForcePathStyle: true},
		}
		t.Setenv("MEDIA_S3_PRIMARY_ACCESS_KEY_ID", "ak")
		t.Setenv("MEDIA_S3_PRIMARY_SECRET_ACCESS_KEY", "sk")

		cfg, err := LoadConfigFromEnv()
		if err != nil {
			t.Fatalf("LoadConfigFromEnv: %v", err)
		}
		if cfg.CacheDir != "/tmp/media-cache" {
			t.Errorf("CacheDir = %q", cfg.CacheDir)
		}
		if len(cfg.Endpoints) != 1 || cfg.Endpoints[0].ID != "primary" || cfg.Endpoints[0].AccessKeyID != "ak" {
			t.Errorf("Endpoints = %+v", cfg.Endpoints)
		}
	})
}
