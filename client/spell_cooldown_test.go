package client

import (
	"encoding/binary"
	"testing"
	"time"
)

// spellCooldownPacket builds SMSG_SPELL_COOLDOWN as AzerothCore does
// (Unit::BuildCooldownPacket, Unit.cpp:18107-18126): guid u64, flags u8,
// then (spellId u32, ms u32) pairs.
func spellCooldownPacket(guid uint64, flags uint8, pairs ...[2]uint32) []byte {
	b := binary.LittleEndian.AppendUint64(nil, guid)
	b = append(b, flags)
	for _, p := range pairs {
		b = binary.LittleEndian.AppendUint32(b, p[0])
		b = binary.LittleEndian.AppendUint32(b, p[1])
	}
	return b
}

func TestHandleSpellCooldownSkipsFlagsByte(t *testing.T) {
	const me = 0x0000_0000_0000_0042
	for _, tc := range []struct {
		name  string
		flags uint8
		pairs [][2]uint32
	}{
		{"one spell, INCLUDE_GCD (Spell.cpp:5236)", 0x1, [][2]uint32{{133, 8000}}},
		{"one spell, no flags", 0x0, [][2]uint32{{2136, 6000}}},
		{"two spells, event cooldowns", 0x2, [][2]uint32{{20271, 10000}, {53408, 60000}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &WorldClient{charGUID: me, cooldowns: map[uint32]*SpellCooldown{}}
			start := time.Now()
			w.handleSpellCooldown(spellCooldownPacket(me, tc.flags, tc.pairs...))
			if len(w.cooldowns) != len(tc.pairs) {
				t.Fatalf("got %d cooldowns %v, want %d", len(w.cooldowns), keys(w.cooldowns), len(tc.pairs))
			}
			for _, p := range tc.pairs {
				cd := w.cooldowns[p[0]]
				if cd == nil {
					t.Fatalf("spell %d missing; got %v", p[0], keys(w.cooldowns))
				}
				want := start.Add(time.Duration(p[1]) * time.Millisecond)
				if d := cd.ExpiresAt.Sub(want); d < 0 || d > time.Second {
					t.Fatalf("spell %d expires %v, want about %v", p[0], cd.ExpiresAt, want)
				}
			}
		})
	}
}

func TestHandleSpellCooldownOtherCasterAndShort(t *testing.T) {
	w := &WorldClient{charGUID: 1, cooldowns: map[uint32]*SpellCooldown{}}
	w.handleSpellCooldown(spellCooldownPacket(2, 0, [2]uint32{133, 1000})) // a pet's cooldown
	w.handleSpellCooldown(spellCooldownPacket(1, 0)[:8])                   // truncated: no flags byte
	w.handleSpellCooldown(spellCooldownPacket(1, 0))                       // header only
	if len(w.cooldowns) != 0 {
		t.Fatalf("got %v, want none", keys(w.cooldowns))
	}
}

func keys(m map[uint32]*SpellCooldown) []uint32 {
	out := make([]uint32, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
