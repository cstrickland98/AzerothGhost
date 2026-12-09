package e2eharness

import (
	"testing"
	"time"

	"github.com/azerothcore/AzerothGhost/client"
)

// Client-visible completion state, the protocol side of the durable quest and achievement
// facets: tests keep the Fx.LoadCharacter check and add these as a second assertion.

// DefaultProtocolCheckTimeout bounds QuestsCompleted and the achievement-earned wait.
const DefaultProtocolCheckTimeout = 5 * time.Second

// QuestsCompleted sends CMSG_QUERY_QUESTS_COMPLETED and returns the rewarded quests the server
// reports for the live character (no save needed). A send error or no response is a harness
// failure.
func (b *ScenarioBot) QuestsCompleted(t *testing.T) map[uint32]bool {
	t.Helper()
	set, err := b.World.QueryQuestsCompleted(DefaultProtocolCheckTimeout)
	if err != nil {
		HarnessFailf(t, "%s quests completed query: %v", b.Name, err)
	}
	t.Logf("%s SMSG_QUERY_QUESTS_COMPLETED_RESPONSE: %d rewarded quest(s)", b.Name, len(set))
	return set
}

// ArmAchievementEarned arms SMSG_ACHIEVEMENT_EARNED for achievementID on this bot's character.
// Arm before the action that grants it (the packet is sent once). The caller decides how a
// missing packet fails the test. Call cancel when done.
func (b *ScenarioBot) ArmAchievementEarned(achievementID uint32) (wait func(timeout time.Duration) (client.AchievementEarned, error), cancel func()) {
	return b.World.ArmAchievementEarned(achievementID)
}
