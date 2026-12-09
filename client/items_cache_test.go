package client

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// itemCreateBlock builds an SMSG_UPDATE_OBJECT body with one CREATE_OBJECT
// block for an item: no movement data, values OBJECT_FIELD_ENTRY and
// ITEM_FIELD_OWNER, as AzerothCore sends the owner its new items.
func itemCreateBlock(guid uint64, entry uint32, owner uint64) []byte {
	var b bytes.Buffer
	le := func(v any) { _ = binary.Write(&b, binary.LittleEndian, v) }
	le(uint32(1)) // block count
	b.WriteByte(UpdateTypeCreateObject)
	var mask byte
	var packed []byte
	for i := 0; i < 8; i++ {
		if by := byte(guid >> (8 * i)); by != 0 {
			mask |= 1 << i
			packed = append(packed, by)
		}
	}
	b.WriteByte(mask)
	b.Write(packed)
	b.WriteByte(ObjectTypeItem)
	le(uint16(0))  // update flags: none
	b.WriteByte(1) // one mask block
	le(uint32(1<<UnitFieldEntry | 1<<ItemFieldOwner | 1<<(ItemFieldOwner+1)))
	le(entry)
	le(uint32(owner))
	le(uint32(owner >> 32))
	return b.Bytes()
}

func TestItemsByEntryFromCreateBlock(t *testing.T) {
	w := NewWorldClient("x", nil, nil)
	const charter = 5863
	w.handleUpdateObject(itemCreateBlock(0x4000000000000123, charter, 42))
	w.handleUpdateObject(itemCreateBlock(0x4000000000000124, 25, 42))

	items := w.ItemsByEntry(charter)
	if len(items) != 1 {
		t.Fatalf("items: %d", len(items))
	}
	it := items[0]
	if it.GUID != 0x4000000000000123 || it.TypeID != ObjectTypeItem || it.Entry != charter {
		t.Fatalf("item: guid=0x%X type=%d entry=%d", it.GUID, it.TypeID, it.Entry)
	}
	if owner := it.GUIDField(ItemFieldOwner); owner != 42 {
		t.Fatalf("owner: %d", owner)
	}
	if len(w.ItemsByEntry(1)) != 0 {
		t.Fatal("no item with entry 1")
	}
	// Items have no position, so the distance prune keeps them.
	w.pruneObjectsBeyond(0, 0, 0, 1)
	if len(w.ItemsByEntry(charter)) != 1 {
		t.Fatal("prune dropped the item")
	}
}
