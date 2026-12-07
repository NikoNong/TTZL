package savemanager

import (
	"bytes"
	"path/filepath"
	"testing"
)

// The original native ledger owns recovery of partial trailing records. Desktop
// transfer must preserve it exactly, including that tail, and never HQ-seal it.
func TestClaimLedgerSurvivesTransferAndKeepsOriginalMergeBase(t *testing.T) {
	m, dir := managerFixture(t)
	name := "ew6claims_v1.bin"
	ledger := []byte{1, 0, 0, 0, 0, 0, 0, 0, 2, 0, 0, 0, 3, 0, 0, 0, 99}
	base := fixtureFiles(Original, "desktop", stage(10001, 1))
	base[name] = ledger
	writeFixture(t, dir, base)
	out, err := m.Export(Original, dir)
	if err != nil {
		t.Fatal(err)
	}
	packed, err := readArchive(out, false)
	if err != nil || !bytes.Equal(packed.files[name], ledger) {
		t.Fatalf("export lost or changed claim records: %v", err)
	}
	backup, err := m.createBackup(Original, dir, "claims", mustSnapshot(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, dir, map[string][]byte{name: []byte("changed")})
	if _, err = m.Restore(Original, dir, backup.ID); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mustSnapshot(t, dir)[name], ledger) {
		t.Fatal("restore changed the claim ledger")
	}
	for _, target := range []Target{Original, Crownless} {
		dest := filepath.Join(t.TempDir(), string(target))
		writeFixture(t, dest, fixtureFiles(target, "other-device", stage(10001, 1)))
		req := ImportRequest{Destination: target, ExpectedSource: Original, ProfileDir: dest, ZIP: out}
		if target == Original {
			req.Operation = DirectOriginal
		}
		plan, e := m.Preview(req)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = m.Apply(plan); e != nil {
			t.Fatal(e)
		}
		if !bytes.Equal(mustSnapshot(t, dest)[name], ledger) {
			t.Fatal("identity rebinding or format conversion changed claim records")
		}
	}
	source := fixtureFiles(Crownless, "source", stage(10001, 3))
	source[name] = []byte("different Crownless claims")
	merged, _, err := mergeOriginal(zipFixture(t, source), out, Catalog296)
	if err != nil {
		t.Fatal(err)
	}
	packed, err = readArchive(merged, false)
	if err != nil || !bytes.Equal(packed.files[name], ledger) {
		t.Fatalf("progress merge replaced the original claim ledger: %v", err)
	}
	for _, name := range []string{"ew6claims_v1.tmp", "ew6claims_v1.baktmp", "other.bin"} {
		if allowedName(name) {
			t.Fatal("allowed unrelated or in-progress file", name)
		}
	}
}
