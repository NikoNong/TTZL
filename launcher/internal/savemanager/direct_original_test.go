package savemanager

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"
)

func TestDirectOriginalImportPreservesNativeFormatIdentityAndSettings(t *testing.T) {
	m, dir := managerFixture(t)
	before := fixtureFiles(Original, "desktop-original", stage(10001, 1))
	before["settings.cfg"] = []byte("desktop original settings")
	before["update.json"] = []byte("desktop update identity")
	before["newindex.json"] = []byte("desktop index identity")
	writeFixture(t, dir, before)
	incoming := fixtureFiles(Original, "phone-original", stage(10001, 3))
	incoming[headquarters] = makeHQ(Original, "phone-original", stage(10001, 3), encodedScalar(7, 999))
	incoming[headquartersBackup] = append([]byte(nil), incoming[headquarters]...)
	incoming["other.sav"] = append([]byte(nil), incoming[headquarters]...)
	incoming["settings.cfg"] = []byte("phone settings")
	incoming["update.json"] = []byte("phone update identity")
	incoming["newindex.json"] = []byte("phone index identity")
	incoming["mcs101.meta"] = makeSlotMeta(3)
	incoming["mcs101.sav"] = makeManualBattle()
	delete(incoming, "skin_stats.sav")
	plan, err := m.Preview(ImportRequest{Destination: Original, Operation: DirectOriginal, ExpectedSource: Original, ProfileDir: dir, ZIP: zipFixture(t, incoming)})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Preview.ExportOnly || !plan.Preview.DeviceRebound || plan.Preview.Operation != DirectOriginal || plan.Preview.Source != Original {
		t.Fatalf("unexpected original preview %+v", plan.Preview)
	}
	if _, err = m.ExportMerged(plan); err == nil {
		t.Fatal("direct original import exposed progress export")
	}
	m.options.IsRunning = func(target Target) bool {
		if target != Original {
			t.Fatalf("checked wrong target %s", target)
		}
		return true
	}
	if _, err = m.Apply(plan); !errors.Is(err, ErrRunning) {
		t.Fatal(err)
	}
	m.options.IsRunning = nil
	// The private operation cannot be redirected by presentation fields.
	plan.Preview.ExportOnly = true
	plan.Preview.Destination = Crownless
	backup, err := m.Apply(plan)
	if err != nil {
		t.Fatal(err)
	}
	if backup.Target != Original {
		t.Fatal("wrong backup target")
	}
	after := mustSnapshot(t, dir)
	for _, name := range []string{uuidFile, "settings.cfg", "update.json", "newindex.json"} {
		if !bytes.Equal(after[name], before[name]) {
			t.Fatalf("replaced local identity or settings: %s", name)
		}
	}
	for _, name := range []string{headquarters, headquartersBackup, "other.sav"} {
		if err = checkHQ(after[name]); err != nil {
			t.Fatal(err)
		}
		if hqTarget(after[name]) != Original {
			t.Fatalf("sealed original HQ as Crownless: %s", name)
		}
		id, e := deviceID(after[name])
		if e != nil || id != "desktop-original" {
			t.Fatalf("wrong original identity for %s: %s %v", name, id, e)
		}
		srcFields, e := fields(incoming[name][28:])
		if e != nil {
			t.Fatal(e)
		}
		dstFields, e := fields(after[name][28:])
		if e != nil {
			t.Fatal(e)
		}
		if !bytes.Equal(replaceFields(srcFields, 3, nil), replaceFields(dstFields, 3, nil)) {
			t.Fatalf("full import changed source original progress or assets: %s", name)
		}
	}
	for _, name := range []string{"mcs101.meta", "mcs101.sav"} {
		if !bytes.Equal(after[name], incoming[name]) {
			t.Fatalf("changed original manual slot: %s", name)
		}
	}
	if _, ok := after["skin_stats.sav"]; ok {
		t.Fatal("kept missing personal sidecar")
	}
	if _, err = m.Restore(Original, dir, backup.ID); err != nil {
		t.Fatal(err)
	}
	if !sameFiles(before, mustSnapshot(t, dir)) {
		t.Fatal("could not restore pre-import original profile")
	}
}

func TestDirectOriginalRejectsDisguisedCrownlessAndIncompleteInput(t *testing.T) {
	mutations := map[string]func(map[string][]byte){
		"crownless-main":     func(f map[string][]byte) { f[headquarters] = makeHQ(Crownless, "source", stage(10001, 3), nil) },
		"crownless-backup":   func(f map[string][]byte) { f[headquartersBackup] = makeHQ(Crownless, "source", stage(10001, 3), nil) },
		"crownless-other":    func(f map[string][]byte) { f["other.sav"] = makeHQ(Crownless, "source", stage(10001, 3), nil) },
		"crownless-extra-hq": func(f map[string][]byte) { f["extra.sav"] = makeHQ(Crownless, "source", stage(10001, 3), nil) },
		"legacy-extension": func(f map[string][]byte) {
			f[headquarters] = makeHQ(Original, "source", stage(10001, 3), encodedBytes(12, encodedScalar(5350020, 1)))
		},
		"test-marker":         func(f map[string][]byte) { f[testProfile] = []byte(testMarker) },
		"crownless-sidecar":   func(f map[string][]byte) { f["crownless_skillpos99.bin"] = []byte("foreign skill layout") },
		"missing-source-uuid": func(f map[string][]byte) { delete(f, uuidFile) },
		"wrong-source-uuid":   func(f map[string][]byte) { f[uuidFile] = makeUUID("another source") },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			m, dir := managerFixture(t)
			before := fixtureFiles(Original, "desktop", stage(10001, 1))
			writeFixture(t, dir, before)
			source := fixtureFiles(Original, "source", stage(10001, 3))
			mutate(source)
			if _, err := m.Preview(ImportRequest{Destination: Original, Operation: DirectOriginal, ProfileDir: dir, ZIP: zipFixture(t, source)}); err == nil {
				t.Fatal("accepted unsafe original source")
			}
			if !sameFiles(before, mustSnapshot(t, dir)) {
				t.Fatal("failed preview changed original")
			}
		})
	}
	m, dir := managerFixture(t)
	source := fixtureFiles(Original, "source", stage(10001, 3))
	if _, err := m.Preview(ImportRequest{Destination: Original, Operation: DirectOriginal, ProfileDir: dir, ZIP: zipFixture(t, source)}); err == nil {
		t.Fatal("original import bypassed local initialization")
	}
	if _, err := m.Preview(ImportRequest{Destination: Original, Operation: DirectOriginal, ProfileDir: dir, ZIP: source[headquarters]}); err == nil {
		t.Fatal("original complete import accepted standalone HQ")
	}
}

func TestExpectedSourceSeparatesFourImportPaths(t *testing.T) {
	original := fixtureFiles(Original, "original-source", stage(10001, 3))
	crownless := fixtureFiles(Crownless, "crownless-source", stage(10001, 3))
	m, dir := managerFixture(t)
	writeFixture(t, dir, fixtureFiles(Crownless, "desktop", stage(10001, 1)))
	for _, src := range []struct {
		target Target
		files  map[string][]byte
	}{{Original, original}, {Crownless, crownless}} {
		for _, expected := range []Target{Original, Crownless} {
			_, err := m.Preview(ImportRequest{Destination: Crownless, ExpectedSource: expected, ProfileDir: dir, ZIP: zipFixture(t, src.files)})
			if (err == nil) != (expected == src.target) {
				t.Fatalf("source %s expected %s err=%v", src.target, expected, err)
			}
		}
	}
	legacy := fixtureFiles(Original, "legacy-device", stage(10001, 1))
	legacy[headquarters] = makeHQ(Original, "legacy-device", stage(10001, 1), encodedBytes(12, encodedScalar(5350020, 1)))
	legacyPlan, err := m.Preview(ImportRequest{Destination: Crownless, ExpectedSource: Crownless, ProfileDir: dir, ZIP: zipFixture(t, legacy)})
	if err != nil || legacyPlan.Preview.Source != Crownless {
		t.Fatalf("legacy Crownless identity was lost: %v", err)
	}
	originalDir := filepath.Join(t.TempDir(), "original")
	writeFixture(t, originalDir, fixtureFiles(Original, "desktop-original", stage(10001, 1)))
	if _, err := m.Preview(ImportRequest{Destination: Original, Operation: DirectOriginal, ExpectedSource: Original, ProfileDir: originalDir, ZIP: zipFixture(t, original)}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Preview(ImportRequest{Destination: Original, Operation: DirectOriginal, ExpectedSource: Crownless, ProfileDir: originalDir, ZIP: zipFixture(t, original)}); err == nil {
		t.Fatal("direct original ignored selected source")
	}
	plan, err := m.Preview(ImportRequest{Destination: Original, ExpectedSource: Crownless, ZIP: zipFixture(t, crownless), OriginalZIP: zipFixture(t, original), OriginalCatalog: Catalog296})
	if err != nil {
		t.Fatal(err)
	}
	plan.Preview.ExportOnly = false
	if _, err = m.Apply(plan); !errors.Is(err, ErrExportOnly) {
		t.Fatal("progress-only plan could write original", err)
	}
	if _, err = m.ExportMerged(plan); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Preview(ImportRequest{Destination: Original, ExpectedSource: Original, ZIP: zipFixture(t, crownless), OriginalZIP: zipFixture(t, original), OriginalCatalog: Catalog296}); err == nil {
		t.Fatal("progress conversion ignored selected source")
	}
	if _, err = m.Preview(ImportRequest{Destination: Crownless, Operation: DirectOriginal, ZIP: zipFixture(t, original)}); err == nil {
		t.Fatal("accepted original operation on Crownless target")
	}
}

func TestDirectOriginalFailureRollsBackAndKeepsOriginalBackup(t *testing.T) {
	m, dir := managerFixture(t)
	before := fixtureFiles(Original, "desktop", stage(10001, 1))
	writeFixture(t, dir, before)
	source := fixtureFiles(Original, "source", stage(10001, 3))
	source["aaa.sav"] = []byte("new original sidecar")
	plan, err := m.Preview(ImportRequest{Destination: Original, Operation: DirectOriginal, ExpectedSource: Original, ProfileDir: dir, ZIP: zipFixture(t, source)})
	if err != nil {
		t.Fatal(err)
	}
	m.afterOperation = func(i int) error {
		if i == 2 {
			return errors.New("injected original import failure")
		}
		return nil
	}
	if _, err = m.Apply(plan); err == nil {
		t.Fatal("injected failure reported success")
	}
	if !sameFiles(before, mustSnapshot(t, dir)) {
		t.Fatal("failed original import changed live saves")
	}
	backups, err := m.ListBackups(Original, dir)
	if err != nil || len(backups) != 1 || backups[0].Target != Original {
		t.Fatalf("missing original backup %v %v", backups, err)
	}
}
