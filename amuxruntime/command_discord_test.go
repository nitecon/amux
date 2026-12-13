package amuxruntime

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitecon/amux/config"
)

func TestServerDiscordConfigurationFailsBeforeOpeningState(t *testing.T) {
	for _, test := range []struct {
		name     string
		settings config.Server
		token    string
	}{
		{name: "missing guild", settings: config.Server{DiscordTokenEnv: "TEST_DISCORD_TOKEN"}, token: "private-test-token"},
		{name: "missing token environment", settings: config.Server{DiscordGuildID: "123"}},
		{name: "category alone", settings: config.Server{DiscordCategoryID: "456"}},
		{name: "unset token", settings: config.Server{DiscordTokenEnv: "TEST_DISCORD_TOKEN", DiscordGuildID: "123"}},
		{name: "invalid guild", settings: config.Server{DiscordTokenEnv: "TEST_DISCORD_TOKEN", DiscordGuildID: "not-a-snowflake"}, token: "private-test-token"},
		{name: "invalid category", settings: config.Server{DiscordTokenEnv: "TEST_DISCORD_TOKEN", DiscordGuildID: "123", DiscordCategoryID: "invalid"}, token: "private-test-token"},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := filepath.Join(t.TempDir(), "state.db")
			settings := testServerSettings(test.settings)
			settings.Database = database
			var output bytes.Buffer
			t.Setenv("GATEWAY_API_KEY", "test-gateway-key")
			t.Setenv("TEST_DISCORD_TOKEN", test.token)
			err := runServer(context.Background(), t, settings, &output, &output)
			if err == nil {
				t.Fatal("invalid Discord configuration accepted")
			}
			if strings.Contains(err.Error()+output.String(), "private-test-token") {
				t.Fatal("configuration failure exposed the token")
			}
			if _, statErr := os.Stat(database); !os.IsNotExist(statErr) {
				t.Fatalf("invalid configuration opened server state: %v", statErr)
			}
		})
	}
}
