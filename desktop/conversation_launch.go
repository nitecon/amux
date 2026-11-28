package desktop

import (
	"fmt"

	"github.com/nitecon/amux/providers"
)

func conversationLaunchKey(workspace, provider string) string {
	return workspace + "\x00provider\x00" + provider
}

func (b *Browser) conversationLaunchPreferences(provider string) ConversationLaunchPreferences {
	return b.prefs.ConversationLaunch[conversationLaunchKey(workspaceSelectionKey(b.prefKey, b.activeWorkspaceID), provider)]
}

func (b *Browser) saveConversationLaunchPreferences(provider string, prefs ConversationLaunchPreferences) {
	if b.prefs.ConversationLaunch == nil {
		b.prefs.ConversationLaunch = make(map[string]ConversationLaunchPreferences)
	}
	b.prefs.ConversationLaunch[conversationLaunchKey(workspaceSelectionKey(b.prefKey, b.activeWorkspaceID), provider)] = prefs
	b.persist()
	if b.workerPanel != nil {
		b.workerPanel.refreshLaunchSummary()
	}
}

func providerLaunchCommand(id string, prefs providers.Preferences) ([]string, error) {
	provider, ok := providers.Lookup(id)
	if !ok {
		return nil, fmt.Errorf("unsupported provider %q", id)
	}
	return provider.LaunchCommand(prefs)
}
