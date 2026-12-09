package client

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func questsCompletedPayload(ids ...uint32) []byte {
	buf := make([]byte, 4+4*len(ids))
	binary.LittleEndian.PutUint32(buf[0:4], uint32(len(ids)))
	for i, id := range ids {
		binary.LittleEndian.PutUint32(buf[4+4*i:], id)
	}
	return buf
}

func achievementEarnedPayload(guid uint64, id uint32) []byte {
	var b bytes.Buffer
	writePackedGUID(&b, guid)
	tail := make([]byte, 12)
	binary.LittleEndian.PutUint32(tail[0:4], id)
	binary.LittleEndian.PutUint32(tail[4:8], 0x12345678)
	b.Write(tail)
	return b.Bytes()
}

func TestParseQueryQuestsCompletedResponse(t *testing.T) {
	ids, err := ParseQueryQuestsCompletedResponse(questsCompletedPayload(6541, 9889))
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] != 6541 || ids[1] != 9889 {
		t.Fatalf("ids=%v", ids)
	}
	if ids, err := ParseQueryQuestsCompletedResponse(questsCompletedPayload()); err != nil || len(ids) != 0 {
		t.Fatalf("empty: ids=%v err=%v", ids, err)
	}
	if _, err := ParseQueryQuestsCompletedResponse([]byte{1, 0}); err == nil {
		t.Fatal("short packet: want error")
	}
	bad := questsCompletedPayload(1, 2)
	binary.LittleEndian.PutUint32(bad[0:4], 3)
	if _, err := ParseQueryQuestsCompletedResponse(bad); err == nil {
		t.Fatal("count mismatch: want error")
	}
}

func TestQueryQuestsCompletedSendsAndWaits(t *testing.T) {
	w := &WorldClient{}
	var sent []uint16
	w.OnPacketSend = func(op uint16, data []byte) {
		sent = append(sent, op)
		if len(data) != 0 {
			t.Errorf("CMSG_QUERY_QUESTS_COMPLETED payload len=%d, want 0", len(data))
		}
	}
	// No connection: the send fails after OnPacketSend saw it.
	if _, err := w.QueryQuestsCompleted(10 * time.Millisecond); err == nil {
		t.Fatal("want send error without a connection")
	}
	if len(sent) != 1 || sent[0] != CmsgQueryQuestsCompleted {
		t.Fatalf("sent=%v", sent)
	}

	wait, cancel := w.ArmQueryQuestsCompleted()
	defer cancel()
	w.handlePacket(SmsgQueryQuestsCompletedResponse, questsCompletedPayload(6541))
	set, err := wait(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !set[6541] || set[6542] {
		t.Fatalf("set=%v", set)
	}

	wait2, cancel2 := w.ArmQueryQuestsCompleted()
	defer cancel2()
	if _, err := wait2(10 * time.Millisecond); err == nil {
		t.Fatal("want timeout without a response")
	}
}

func TestParseAchievementEarned(t *testing.T) {
	ev, err := ParseAchievementEarned(achievementEarnedPayload(0x0000000000001234, 3917))
	if err != nil {
		t.Fatal(err)
	}
	if ev.PlayerGUID != 0x1234 || ev.AchievementID != 3917 || ev.PackedTime != 0x12345678 {
		t.Fatalf("ev=%+v", ev)
	}
	if _, err := ParseAchievementEarned([]byte{0x01, 0x34, 1, 2}); err == nil {
		t.Fatal("short packet: want error")
	}
}

func TestArmAchievementEarnedFiltersOwnGUIDAndID(t *testing.T) {
	w := &WorldClient{charGUID: 0x1234}
	wait, cancel := w.ArmAchievementEarned(3917)
	defer cancel()
	w.handlePacket(SmsgAchievementEarned, achievementEarnedPayload(0x9999, 3917)) // another player
	w.handlePacket(SmsgAchievementEarned, achievementEarnedPayload(0x1234, 3916)) // other achievement
	if _, err := wait(10 * time.Millisecond); err == nil {
		t.Fatal("want timeout: no matching packet yet")
	}
	w.handlePacket(SmsgAchievementEarned, achievementEarnedPayload(0x1234, 3917))
	ev, err := wait(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if ev.PlayerGUID != 0x1234 || ev.AchievementID != 3917 {
		t.Fatalf("ev=%+v", ev)
	}
}
