package savemanager

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func makeSlotMeta(schema uint32) []byte {
	b := make([]byte, 32)
	copy(b, []byte{'E', 'W', '6', 'M', 'S', 'V', '1', 0})
	binary.LittleEndian.PutUint32(b[8:], schema)
	binary.LittleEndian.PutUint32(b[12:], 10101)
	binary.LittleEndian.PutUint32(b[16:], 50)
	binary.LittleEndian.PutUint32(b[20:], 10101)
	binary.LittleEndian.PutUint64(b[24:], 1796323267)
	return b
}
func makeManualBattle() []byte {
	b := make([]byte, 64)
	binary.LittleEndian.PutUint32(b, originalMagic)
	binary.LittleEndian.PutUint32(b[4:], 4)
	binary.LittleEndian.PutUint32(b[8:], 10101)
	return b
}

func TestManualSlotMetadataUsesOnlyAuditedNamesAndFormat(t *testing.T) {
	for group := 0; group < 3; group++ {
		for slot := 1; slot <= 6; slot++ {
			name := fmt.Sprintf("mcs%d.meta", group*100+slot)
			if !allowedName(name) {
				t.Fatalf("missing audited slot %s", name)
			}
		}
	}
	for _, name := range []string{"mcs0.meta", "mcs7.meta", "mcs100.meta", "mcs107.meta", "mcs200.meta", "mcs207.meta", "mcs301.meta", "mcs01.meta", "other.meta", "mcs101.meta.tmp"} {
		if allowedName(name) {
			t.Fatalf("allowed unknown metadata %s", name)
		}
	}
	for _, schema := range []uint32{2, 3} {
		if err := checkManualMeta(makeSlotMeta(schema)); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkManualMeta(makeSlotMeta(4)); err == nil {
		t.Fatal("accepted unknown slot schema")
	}
	if err := checkManualMeta(makeSlotMeta(3)[:31]); err == nil {
		t.Fatal("accepted truncated metadata")
	}
}

func TestManualSlotPairSurvivesExportBackupRestoreAndCrownlessImport(t *testing.T) {
	m, dir := managerFixture(t)
	files := fixtureFiles(Original, "desktop", stage(10001, 1))
	files["mcs101.meta"] = makeSlotMeta(3)
	files["mcs101.sav"] = makeManualBattle()
	writeFixture(t, dir, files)
	writeFixture(t, dir, map[string][]byte{"other.meta": []byte("not a game slot"), "mcs101.meta.tmp": []byte("unfinished write")})
	out, err := m.Export(Original, dir)
	if err != nil {
		t.Fatal(err)
	}
	pack, err := readArchive(out, false)
	if err != nil {
		t.Fatal(err)
	}
	if !sameFiles(files, pack.files) {
		t.Fatal("export omitted the manual slot or included unknown metadata")
	}
	backup, err := m.createBackup(Original, dir, "test manual slot", mustSnapshot(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, dir, map[string][]byte{"mcs101.meta": makeSlotMeta(2), "mcs101.sav": []byte("changed battle")})
	if _, err = m.Restore(Original, dir, backup.ID); err != nil {
		t.Fatal(err)
	}
	if !sameFiles(files, mustSnapshot(t, dir)) {
		t.Fatal("manual slot restore was not byte exact")
	}
	destination := filepath.Join(t.TempDir(), "crownless")
	writeFixture(t, destination, fixtureFiles(Crownless, "crownless-device", stage(10001, 1)))
	plan, err := m.Preview(ImportRequest{Destination: Crownless, ProfileDir: destination, ZIP: out})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Apply(plan); err != nil {
		t.Fatal(err)
	}
	after := mustSnapshot(t, destination)
	for _, name := range []string{"mcs101.meta", "mcs101.sav"} {
		if !bytes.Equal(after[name], files[name]) {
			t.Fatalf("manual slot was altered or incorrectly sealed as HQ: %s", name)
		}
	}
	source := fixtureFiles(Crownless, "source", stage(10001, 3))
	source["mcs101.meta"] = makeSlotMeta(2)
	source["mcs101.sav"] = []byte("source battle must never reach original")
	merged, _, err := mergeOriginal(zipFixture(t, source), out, Catalog296)
	if err != nil {
		t.Fatal(err)
	}
	mergedPack, err := readArchive(merged, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"mcs101.meta", "mcs101.sav"} {
		if !bytes.Equal(mergedPack.files[name], files[name]) {
			t.Fatalf("progress merge replaced original battle slot: %s", name)
		}
	}
}

// An explicit external profile is read only; neither Export nor this test
// creates backup files or writes anything in that profile.
func TestOriginalManualSlotProfileReadOnly(t *testing.T) {
	dir := os.Getenv("TTZL_SAVE_PROFILE")
	if dir == "" {
		t.Skip("set TTZL_SAVE_PROFILE for read-only manual slot export check")
	}
	before := map[string][]byte{}
	for _, name := range []string{"mcs101.sav", "mcs101.meta"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		before[name] = b
	}
	m, err := New(Options{BackupDir: filepath.Join(t.TempDir(), "backups")})
	if err != nil {
		t.Fatal(err)
	}
	out, err := m.Export(Original, dir)
	if err != nil {
		t.Fatal(err)
	}
	pack, err := readArchive(out, false)
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range before {
		if !bytes.Equal(b, pack.files[name]) {
			t.Fatalf("real slot export changed or omitted %s", name)
		}
		after, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(b, after) {
			t.Fatalf("real profile changed during read-only check: %s", name)
		}
	}
}
