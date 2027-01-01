package db

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssistantMemoryDeliveryTotalBytesAndN1Insert(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC()
	suffix := at.Format("20060102150405.000000000")
	legacyID, currentID := "legacy-"+suffix, "current-"+suffix

	// An N-1 writer names only the old columns. The expand-only migration must
	// accept that insert and give the new column its zero default.
	if _, err := d.pool.Exec(ctx, `INSERT INTO assistant_memory_deliveries
		(delivered_at, extension_id, entry_ids, conversation_id, role, space, project, scene)
		VALUES ($1, 'qa-memory', ARRAY[$2::text], 'qa-conversation', 'main', '', '', 'legacy')`, at, legacyID); err != nil {
		t.Fatalf("N-1 insert without total_bytes: %v", err)
	}
	var legacyBytes int
	if err := d.pool.QueryRow(ctx, `SELECT total_bytes FROM assistant_memory_deliveries WHERE extension_id = 'qa-memory' AND entry_ids && ARRAY[$1::text]`, legacyID).Scan(&legacyBytes); err != nil {
		t.Fatal(err)
	}
	if legacyBytes != 0 {
		t.Fatalf("legacy total_bytes = %d, want 0", legacyBytes)
	}

	row := proto.AssistantMemoryDelivery{DeliveredAt: at, ConversationID: "qa-conversation", Actor: "main", Scene: "standing", TotalBytes: 1234}
	if err := d.InsertAssistantMemoryDelivery(ctx, "qa-memory", []string{currentID}, row); err != nil {
		t.Fatalf("insert with total_bytes: %v", err)
	}
	rows, err := d.ListAssistantMemoryDeliveries(ctx, "qa-memory", proto.AssistantMemoryDeliveriesParams{
		EntryIDs: []proto.AssistantMemoryEntryID{proto.AssistantMemoryEntryID(currentID)}, Since: at.Add(-time.Minute), Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].TotalBytes != 1234 {
		t.Fatalf("current delivery rows = %+v, want one row with 1234 bytes", rows)
	}

	row.TotalBytes = -1
	if err := d.InsertAssistantMemoryDelivery(ctx, "qa-memory", []string{"negative"}, row); err == nil {
		t.Fatal("negative total_bytes was accepted by the writer boundary")
	}
}
