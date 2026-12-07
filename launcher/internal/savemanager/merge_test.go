package savemanager

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestOriginalProgressMergePreservesAssetsAndRewardBytes(t *testing.T) {
	upgradedStage := encodedBytes(2, append(append(encodedScalar(1, 10001), encodedScalar(2, 1)...), encodedBytes(76, []byte("original extra stage field"))...))
	progress := append(upgradedStage, stage(10003, 3)...)
	progress = append(progress, encodedBytes(27, []byte("already claimed rewards"))...)
	progress = append(progress, encodedBytes(3, []byte{0, 8})...)
	stock := fixtureFiles(Original, "stock-device", progress)
	stock["unknown.txt"] = []byte("stock auxiliary must remain")
	source := fixtureFiles(Crownless, "foreign-device", append(append(stage(10001, 3), stage(10003, 1)...), append(stage(10004, 0), stage(9999999, 3)...)...))
	source["source-only.sav"] = []byte("foreign assets never copied")
	m, _ := managerFixture(t)
	plan, err := m.Preview(ImportRequest{Destination: Original, ZIP: zipFixture(t, source), OriginalZIP: zipFixture(t, stock), OriginalCatalog: Catalog11181})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Apply(plan); err != ErrExportOnly {
		t.Fatal(err)
	}
	out, err := m.ExportMerged(plan)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := readArchive(out, false)
	if err != nil {
		t.Fatal(err)
	}
	beforeRoot, beforeProgress := rootAndProgress(t, stock[headquarters])
	afterRoot, afterProgress := rootAndProgress(t, merged.files[headquarters])
	if !bytes.Equal(replaceFields(beforeRoot, 2, nil), replaceFields(afterRoot, 2, nil)) {
		t.Fatal("modified assets, characters, equipment or identity")
	}
	beforeOther, _ := fields(replaceFields(beforeProgress, 2, nil))
	afterOther, _ := fields(replaceFields(afterProgress, 2, nil))
	if !bytes.Equal(replaceFields(beforeOther, 3, nil), replaceFields(afterOther, 3, nil)) {
		t.Fatal("changed rewards or another progress field")
	}
	for n, b := range stock {
		if n != headquarters && n != headquartersBackup && !bytes.Equal(b, merged.files[n]) {
			t.Fatalf("changed stock auxiliary %s", n)
		}
	}
	if _, ok := merged.files["source-only.sav"]; ok {
		t.Fatal("copied source auxiliary")
	}
	if !bytes.Equal(merged.files[headquarters], merged.files[headquartersBackup]) {
		t.Fatal("backup HQ differs")
	}
	st, err := stages(afterProgress)
	if err != nil {
		t.Fatal(err)
	}
	if st.stars[10001] != 3 || st.stars[10002] != 0 || st.stars[10003] != 3 {
		t.Fatalf("stage stars %v", st.stars)
	}
	wrapped, err := fields(st.raw[10001])
	if err != nil {
		t.Fatal(err)
	}
	entry, err := fields(wrapped[0].body)
	if err != nil {
		t.Fatal(err)
	}
	extra, err := single(entry, 76, 2, true)
	if err != nil || string(extra.body) != "original extra stage field" {
		t.Fatal("lost target stage unknown field while improving stars")
	}
	if _, ok := st.stars[9999999]; ok {
		t.Fatal("unknown incoming stage copied")
	}
	if plan.Preview.Merge.Improved != 1 || plan.Preview.Merge.Ignored != 1 {
		t.Fatalf("summary %+v", plan.Preview.Merge)
	}
}

func TestNewCatalogPreservesChangedMeaningStages(t *testing.T) {
	var progress []byte
	protected := []int{506, 17708, 90001, 90002, 90006, 90008}
	for _, id := range protected {
		body := append(encodedScalar(1, uint64(id)), encodedScalar(2, 1)...)
		body = append(body, encodedBytes(71, []byte("target-specific stage data"))...)
		progress = append(progress, encodedBytes(2, body)...)
	}
	progress = append(progress, stage(10815, 1)...)
	stock := fixtureFiles(Original, "stock", progress)
	var from []byte
	for _, id := range protected {
		from = append(from, stage(id, 3)...)
	}
	from = append(from, stage(10815, 3)...)
	source := fixtureFiles(Crownless, "foreign", from)
	out, sum, err := mergeOriginal(zipFixture(t, source), zipFixture(t, stock), Catalog296)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := readArchive(out, false)
	if err != nil {
		t.Fatal(err)
	}
	_, oldp := rootAndProgress(t, stock[headquarters])
	_, newp := rootAndProgress(t, merged.files[headquarters])
	oldst, _ := stages(oldp)
	newst, _ := stages(newp)
	for _, id := range protected {
		if !bytes.Equal(oldst.raw[id], newst.raw[id]) {
			t.Fatalf("modified protected target stage %d", id)
		}
	}
	if _, ok := newst.stars[20801]; !ok {
		t.Fatal("new target follow rule not used")
	}
	if sum.Ignored != len(protected) {
		t.Fatalf("ignored=%d", sum.Ignored)
	}
}

func TestOriginalMergeRejectsUnsafeReferencesAndTestProfiles(t *testing.T) {
	base := fixtureFiles(Original, "stock", stage(10001, 1))
	source := fixtureFiles(Crownless, "source", stage(10001, 3))
	sourceZIP := zipFixture(t, source)
	mutations := map[string]func(map[string][]byte){"crownless-marker": func(f map[string][]byte) { f["crownless_any.cfg"] = nil }, "wrong-uuid": func(f map[string][]byte) { f[uuidFile] = makeUUID("other") }, "crownless-hq": func(f map[string][]byte) { f[headquarters] = makeHQ(Crownless, "stock", stage(10001, 1), nil) }, "extension": func(f map[string][]byte) {
		f[headquarters] = makeHQ(Original, "stock", stage(10001, 1), encodedBytes(12, encodedScalar(5350020, 1)))
	}, "unknown-stock-stage": func(f map[string][]byte) { f[headquarters] = makeHQ(Original, "stock", stage(9876543, 1), nil) }, "duplicate-stage": func(f map[string][]byte) {
		f[headquarters] = makeHQ(Original, "stock", append(stage(10001, 1), stage(10001, 2)...), nil)
	}}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			f := cloneFiles(base)
			mutate(f)
			if _, _, err := mergeOriginal(sourceZIP, zipFixture(t, f), Catalog11181); err == nil {
				t.Fatal("unsafe original accepted")
			}
		})
	}
	source[testProfile] = []byte(testMarker)
	if _, _, err := mergeOriginal(zipFixture(t, source), zipFixture(t, base), Catalog11181); err == nil {
		t.Fatal("test profile allowed back to original")
	}
	if _, _, err := mergeOriginal(sourceZIP, zipFixture(t, base), ""); err == nil {
		t.Fatal("guessed target catalog")
	}
}

func TestUnplayedSourceDoesNotUnlockAndNoChangeReturnsExactZIP(t *testing.T) {
	stock := zipFixture(t, fixtureFiles(Original, "stock", stage(10001, 1)))
	source := zipFixture(t, fixtureFiles(Crownless, "source", stage(10101, 0)))
	out, sum, err := mergeOriginal(source, stock, Catalog11181)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Changed || !bytes.Equal(out, stock) {
		t.Fatal("unplayed access migrated or no-op ZIP changed")
	}
}

// Optional external fixtures are read-only. Nothing from a user's archive is
// copied into the source tree, fixtures, logs or published packages.
func TestUserArchivesReadOnly(t *testing.T) {
	root := os.Getenv("TTZL_SAVE_FIXTURE_DIR")
	if root == "" {
		t.Skip("set TTZL_SAVE_FIXTURE_DIR for external read-only compatibility checks")
	}
	wanted := map[string]bool{"ew6_savegame.zip": false, "Purgatory-Crownless-Full-Unlock-Save-2.9.13.zip": false, "Purgatory-Crownless-Starter-Save-2.9.16.zip": false}
	archives := map[string][]byte{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if _, ok := wanted[d.Name()]; !ok {
			return nil
		}
		b, err := readRegular(path, MaxArchiveSize)
		if err != nil {
			return err
		}
		beforeHash := digest(b)
		a, err := readArchive(b, false)
		if err != nil {
			return err
		}
		if len(a.files) == 0 {
			t.Fatal("empty real archive")
		}
		if err = checkHQ(a.files[headquarters]); err != nil {
			return err
		}
		again, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if digest(again) != beforeHash {
			t.Fatal("external fixture modified")
		}
		wanted[d.Name()] = true
		archives[d.Name()] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, found := range wanted {
		if !found {
			t.Fatalf("missing external fixture %s", name)
		}
	}
	stock := archives["ew6_savegame.zip"]
	starter := archives["Purgatory-Crownless-Starter-Save-2.9.16.zip"]
	stockPack, err := readArchive(stock, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = originalImportReference(stockPack.files); err != nil {
		t.Fatal(err)
	}
	for name, b := range archives {
		pack, e := readArchive(b, false)
		if e != nil {
			t.Fatal(e)
		}
		kind, e := identifySource(pack.files)
		if e != nil {
			t.Fatal(e)
		}
		expected := Crownless
		if name == "ew6_savegame.zip" {
			expected = Original
		}
		if kind != expected {
			t.Fatalf("real archive source misidentified: %s", name)
		}
	}
	for _, catalog := range []Catalog{Catalog11181, Catalog296} {
		out, summary, err := mergeOriginal(starter, stock, catalog)
		if err != nil {
			t.Fatal(err)
		}
		if summary.Changed || !bytes.Equal(out, stock) {
			t.Fatal("real starter no-op merge changed the supplied original ZIP")
		}
	}
	if _, _, err := mergeOriginal(archives["Purgatory-Crownless-Full-Unlock-Save-2.9.13.zip"], stock, Catalog11181); err == nil {
		t.Fatal("real personal test profile was allowed back to original")
	}
}
