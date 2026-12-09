package client

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"time"
)

// Client-visible completion state: the rewarded-quest list
// (CMSG_QUERY_QUESTS_COMPLETED) and earned achievements (SMSG_ACHIEVEMENT_EARNED).

// AchievementEarned is the parsed SMSG_ACHIEVEMENT_EARNED payload
// (AC AchievementMgr::SendAchievementEarned).
type AchievementEarned struct {
	PlayerGUID    uint64
	AchievementID uint32
	PackedTime    uint32 // ByteBuffer::AppendPackedTime
}

// SendQueryQuestsCompleted asks for the character's rewarded quests (CMSG_QUERY_QUESTS_COMPLETED,
// no payload). The server answers with SMSG_QUERY_QUESTS_COMPLETED_RESPONSE.
func (w *WorldClient) SendQueryQuestsCompleted() error {
	return w.sendPacket(CmsgQueryQuestsCompleted, nil)
}

// ParseQueryQuestsCompletedResponse decodes SMSG_QUERY_QUESTS_COMPLETED_RESPONSE:
// u32 count, then count u32 quest ids.
func ParseQueryQuestsCompletedResponse(data []byte) ([]uint32, error) {
	if len(data) < 4 {
		return nil, fmt.Errorf("quests completed response: short packet len=%d", len(data))
	}
	n := binary.LittleEndian.Uint32(data[0:4])
	if uint64(len(data)-4) != uint64(n)*4 {
		return nil, fmt.Errorf("quests completed response: count=%d but %d payload bytes", n, len(data)-4)
	}
	ids := make([]uint32, n)
	for i := range ids {
		ids[i] = binary.LittleEndian.Uint32(data[4+4*i:])
	}
	return ids, nil
}

// ArmQueryQuestsCompleted installs a waiter for SMSG_QUERY_QUESTS_COMPLETED_RESPONSE. Arm before
// SendQueryQuestsCompleted; wait returns the rewarded set. Call cancel when done.
func (w *WorldClient) ArmQueryQuestsCompleted() (wait func(timeout time.Duration) (map[uint32]bool, error), cancel func()) {
	type result struct {
		ids []uint32
		err error
	}
	ch := make(chan result, 1)
	cancel = w.AddPacketHook(func(op uint16, data []byte) {
		if op != SmsgQueryQuestsCompletedResponse {
			return
		}
		ids, err := ParseQueryQuestsCompletedResponse(data)
		select {
		case ch <- result{ids, err}:
		default:
		}
	})
	wait = func(timeout time.Duration) (map[uint32]bool, error) {
		if timeout <= 0 {
			timeout = 5 * time.Second
		}
		select {
		case r := <-ch:
			if r.err != nil {
				return nil, r.err
			}
			set := make(map[uint32]bool, len(r.ids))
			for _, id := range r.ids {
				set[id] = true
			}
			return set, nil
		case <-time.After(timeout):
			return nil, fmt.Errorf("no SMSG_QUERY_QUESTS_COMPLETED_RESPONSE within %s", timeout)
		}
	}
	return wait, cancel
}

// QueryQuestsCompleted sends CMSG_QUERY_QUESTS_COMPLETED and returns the rewarded quests the
// server reports for the logged-in character.
func (w *WorldClient) QueryQuestsCompleted(timeout time.Duration) (map[uint32]bool, error) {
	wait, cancel := w.ArmQueryQuestsCompleted()
	defer cancel()
	if err := w.SendQueryQuestsCompleted(); err != nil {
		return nil, fmt.Errorf("send CMSG_QUERY_QUESTS_COMPLETED: %w", err)
	}
	return wait(timeout)
}

// ParseAchievementEarned decodes SMSG_ACHIEVEMENT_EARNED: packed player GUID, u32 achievement id,
// u32 packed time, u32 0.
func ParseAchievementEarned(data []byte) (*AchievementEarned, error) {
	r := bytes.NewReader(data)
	guid, err := readPackedGUID(r)
	if err != nil {
		return nil, fmt.Errorf("achievement earned: guid: %w", err)
	}
	var fixed [8]byte
	if _, err := io.ReadFull(r, fixed[:]); err != nil {
		return nil, fmt.Errorf("achievement earned: short packet len=%d", len(data))
	}
	return &AchievementEarned{
		PlayerGUID:    guid,
		AchievementID: binary.LittleEndian.Uint32(fixed[0:4]),
		PackedTime:    binary.LittleEndian.Uint32(fixed[4:8]),
	}, nil
}

// ArmAchievementEarned installs a waiter for SMSG_ACHIEVEMENT_EARNED of achievementID for this
// client's own character (the server also sends it for players in range). Arm before the action
// that grants the achievement: the packet is sent once.
func (w *WorldClient) ArmAchievementEarned(achievementID uint32) (wait func(timeout time.Duration) (AchievementEarned, error), cancel func()) {
	ch := make(chan AchievementEarned, 1)
	cancel = w.AddPacketHook(func(op uint16, data []byte) {
		if op != SmsgAchievementEarned {
			return
		}
		ev, err := ParseAchievementEarned(data)
		if err != nil || ev.AchievementID != achievementID {
			return
		}
		if own := w.CharGUID(); own != 0 && ev.PlayerGUID != own {
			return
		}
		select {
		case ch <- *ev:
		default:
		}
	})
	wait = func(timeout time.Duration) (AchievementEarned, error) {
		if timeout <= 0 {
			timeout = 5 * time.Second
		}
		select {
		case ev := <-ch:
			return ev, nil
		case <-time.After(timeout):
			return AchievementEarned{}, fmt.Errorf("no SMSG_ACHIEVEMENT_EARNED for %d within %s", achievementID, timeout)
		}
	}
	return wait, cancel
}
