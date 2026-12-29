package config_test

import (
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
)

func TestConfigCloneCopiesReferenceFields(t *testing.T) {
	original := config.DefaultConfig()
	original.Auth.WebAuthnRPOrigins = []string{"https://one.example"}
	original.Media.Endpoints = []config.MediaEndpointConfig{{ID: "one"}}
	original.LLM.Features = map[string]config.FeatureConfig{"chat": {Tier: "small"}}
	cloned := original.Clone()

	cloned.Auth.WebAuthnRPOrigins[0] = "https://two.example"
	cloned.Media.Endpoints[0].ID = "two"
	cloned.LLM.Tiers["small"] = config.TierConfig{Model: "changed"}
	cloned.LLM.Features["chat"] = config.FeatureConfig{Tier: "tiny"}

	if original.Auth.WebAuthnRPOrigins[0] != "https://one.example" {
		t.Fatal("clone shares WebAuthn origins with original")
	}
	if original.Media.Endpoints[0].ID != "one" {
		t.Fatal("clone shares media endpoints with original")
	}
	if original.LLM.Tiers["small"].Model == "changed" {
		t.Fatal("clone shares tier map with original")
	}
	if original.LLM.Features["chat"].Tier != "small" {
		t.Fatal("clone shares feature map with original")
	}
}
