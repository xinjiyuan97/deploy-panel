package installer

import "testing"

func TestCatalogOnlyContainsFixedCommands(t *testing.T) {
	s := &Service{manager: "apt"}
	items := s.Catalog()
	if len(items) != 5 {
		t.Fatalf("expected five catalog items, got %d", len(items))
	}
	for _, item := range items {
		if item.Command == "" || item.Confirm != "INSTALL "+item.ID {
			t.Fatalf("bad catalog item: %+v", item)
		}
	}
}

func TestLimitedBuffer(t *testing.T) {
	var b limitedBuffer
	payload := make([]byte, maxOutputBytes+100)
	if n, _ := b.Write(payload); n != len(payload) {
		t.Fatalf("writer must report full consumption, got %d", n)
	}
	if len(b.buf.Bytes()) != maxOutputBytes || !b.truncated {
		t.Fatal("output limit was not enforced")
	}
}
