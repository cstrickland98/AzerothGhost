package e2eharness

import (
	"testing"

	"github.com/azerothcore/AzerothGhost/client"
)

func charterItem(guid, owner uint64) *client.WorldObject {
	return &client.WorldObject{
		GUID: guid, TypeID: client.ObjectTypeItem, Entry: ItemGuildCharter,
		Values: map[uint16]uint32{
			client.ItemFieldOwner:     uint32(owner),
			client.ItemFieldOwner + 1: uint32(owner >> 32),
		},
	}
}

func TestNewOwnedItem(t *testing.T) {
	const owner = 0x10
	old := charterItem(0x4000000000000005, owner)
	other := charterItem(0x4000000000000009, 0x11) // someone else's charter
	before := map[uint64]bool{old.GUID: true}
	if g := newOwnedItem([]*client.WorldObject{old, other}, owner, before); g != 0 {
		t.Fatalf("nothing new for the owner: 0x%X", g)
	}
	fresh := charterItem(0x4000000000000007, owner)
	if g := newOwnedItem([]*client.WorldObject{old, other, fresh}, owner, before); g != fresh.GUID {
		t.Fatalf("got 0x%X", g)
	}
}
