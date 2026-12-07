package savemanager

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeHQ(t Target, device string, progress []byte, corps []byte) []byte {
	previous := make([]byte, 28)
	binary.LittleEndian.PutUint32(previous[4:], 117)
	body := append(encodedBytes(1, corps), encodedBytes(2, progress)...)
	body = append(body, encodedBytes(3, []byte(device))...)
	body = append(body, encodedBytes(19, []byte("original unknown root field"))...)
	return rebuildHQ(previous, body, t)
}
func makeUUID(id string) []byte {
	b := make([]byte, 28+len(id))
	binary.LittleEndian.PutUint32(b, 1)
	binary.LittleEndian.PutUint32(b[4:], uint32(len(id)))
	copy(b[28:], id)
	copy(b[12:28], gameMD5(b[28:], "androiduuid"))
	return b
}
func makeDifficulty(level uint32) []byte {
	b := make([]byte, 20)
	binary.LittleEndian.PutUint32(b, 0x44323918)
	binary.LittleEndian.PutUint32(b[4:], 1)
	binary.LittleEndian.PutUint32(b[8:], level)
	binary.LittleEndian.PutUint32(b[16:], crc32.ChecksumIEEE(b[:16]))
	return b
}
func fixtureFiles(target Target, id string, progress []byte) map[string][]byte {
	hq := makeHQ(target, id, progress, append(encodedScalar(7, 123456), encodedBytes(12, encodedScalar(1, 19))...))
	return map[string][]byte{headquarters: hq, headquartersBackup: append([]byte(nil), hq...), uuidFile: makeUUID(id), "settings.cfg": []byte("setting\x00"), "general_stars.sav": []byte("owned-growth"), "skin_stats.sav": []byte("stock-skins")}
}
func zipFixture(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	b, err := writeZIP(files, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func writeFixture(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	for n, b := range files {
		if err := writeAtomic(filepath.Join(dir, filepath.FromSlash(n)), b); err != nil {
			t.Fatal(err)
		}
	}
}
func managerFixture(t *testing.T) (*Manager, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "profile")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	m, err := New(Options{BackupDir: filepath.Join(root, "backups")})
	if err != nil {
		t.Fatal(err)
	}
	return m, dir
}
func mustSnapshot(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	v, err := snapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func rootAndProgress(t *testing.T, hq []byte) ([]field, []field) {
	t.Helper()
	root, err := fields(hq[28:])
	if err != nil {
		t.Fatal(err)
	}
	p, err := single(root, 2, 2, true)
	if err != nil {
		t.Fatal(err)
	}
	progress, err := fields(p.body)
	if err != nil {
		t.Fatal(err)
	}
	return root, progress
}

func TestImportBackupRestorePreservesIdentityAndResources(t *testing.T) {
	m, dir := managerFixture(t)
	before := fixtureFiles(Crownless, "desktop-identity", stage(10001, 1))
	before[difficultyFile] = makeDifficulty(1)
	before["files/ew6_buff_state_v1.dat"] = []byte("old buffs")
	before[testProfile] = []byte(testMarker)
	writeFixture(t, dir, before)
	resource := filepath.Join(dir, "cache", "large-cg.dat")
	if err := writeAtomic(resource, []byte("resource excluded")); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(filepath.Join(dir, "runtime.log"), []byte("unrelated")); err != nil {
		t.Fatal(err)
	}
	incoming := fixtureFiles(Original, "other-device", stage(10001, 3))
	incoming[difficultyFile] = makeDifficulty(3)
	delete(incoming, "skin_stats.sav")
	incoming["new.sav"] = []byte("new sidecar")
	incoming["update.json"] = []byte("ignored device data")
	incoming["crownless_test_reset149.cfg"] = []byte("obsolete wipe instruction")
	incoming["note.txt"] = []byte("readme")
	plan, err := m.Preview(ImportRequest{Destination: Crownless, ProfileDir: dir, ZIP: zipFixture(t, incoming)})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Preview.DeviceRebound || plan.Preview.Source != Original {
		t.Fatalf("preview=%+v", plan.Preview)
	}
	// Public presentation fields cannot redirect the already validated operation.
	plan.Preview.Destination = Original
	backup, err := m.Apply(plan)
	if err != nil {
		t.Fatal(err)
	}
	after := mustSnapshot(t, dir)
	if uuid(after[uuidFile]) != "desktop-identity" {
		t.Fatal("adopted foreign uuid")
	}
	if id, _ := deviceID(after[headquarters]); id != "desktop-identity" {
		t.Fatal("did not retarget identity")
	}
	if hqTarget(after[headquarters]) != Crownless {
		t.Fatal("not sealed to Crownless")
	}
	if !bytes.Equal(after[difficultyFile], before[difficultyFile]) {
		t.Fatal("import adopted another player's difficulty")
	}
	for _, name := range []string{"skin_stats.sav", "files/ew6_buff_state_v1.dat", testProfile, "crownless_test_reset149.cfg", "update.json", "note.txt"} {
		if _, ok := after[name]; ok {
			t.Fatalf("unexpected file %s", name)
		}
	}
	listed, err := m.ListBackups(Crownless, dir)
	if err != nil || len(listed) != 1 || listed[0].ID != backup.ID {
		t.Fatalf("backups=%+v err=%v", listed, err)
	}
	if _, err = m.Apply(plan); err == nil {
		t.Fatal("consumed plan reused")
	}
	if _, err = m.Restore(Crownless, dir, backup.ID); err != nil {
		t.Fatal(err)
	}
	if !sameFiles(before, mustSnapshot(t, dir)) {
		t.Fatal("restore did not exactly recover snapshot")
	}
	b, err := os.ReadFile(resource)
	if err != nil || string(b) != "resource excluded" {
		t.Fatal("touched resource cache")
	}
	if _, err = os.Stat(filepath.Join(dir, "runtime.log")); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Restore(Original, dir, backup.ID); err == nil {
		t.Fatal("accepted wrong-target backup")
	}
}

func TestRunningStaleAndForeignPlansCannotWrite(t *testing.T) {
	m, dir := managerFixture(t)
	before := fixtureFiles(Crownless, "desktop", stage(10001, 1))
	writeFixture(t, dir, before)
	req := ImportRequest{Destination: Crownless, ProfileDir: dir, ZIP: zipFixture(t, fixtureFiles(Original, "foreign", stage(10001, 3)))}
	plan, err := m.Preview(req)
	if err != nil {
		t.Fatal(err)
	}
	m.options.IsRunning = func(Target) bool { return true }
	if _, err = m.Apply(plan); !errors.Is(err, ErrRunning) {
		t.Fatal(err)
	}
	if !sameFiles(before, mustSnapshot(t, dir)) {
		t.Fatal("running game was modified")
	}
	m.options.IsRunning = nil
	other, _ := managerFixture(t)
	if _, err = other.Apply(plan); err == nil {
		t.Fatal("accepted other manager's plan")
	}
	writeFixture(t, dir, map[string][]byte{"settings.cfg": []byte("changed after preview")})
	if _, err = m.Apply(plan); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	backups, err := m.ListBackups(Crownless, dir)
	if err != nil || len(backups) != 0 {
		t.Fatalf("unexpected backup: %v %v", backups, err)
	}
}

func TestOperationFailureRollsBackAndKeepsBackup(t *testing.T) {
	m, dir := managerFixture(t)
	before := fixtureFiles(Crownless, "desktop", stage(10001, 1))
	writeFixture(t, dir, before)
	incoming := fixtureFiles(Crownless, "desktop", stage(10001, 3))
	incoming["aaa.sav"] = []byte("created before failure")
	delete(incoming, "skin_stats.sav")
	plan, err := m.Preview(ImportRequest{Destination: Crownless, ProfileDir: dir, ZIP: zipFixture(t, incoming)})
	if err != nil {
		t.Fatal(err)
	}
	m.afterOperation = func(i int) error {
		if i == 2 {
			return errors.New("injected failure")
		}
		return nil
	}
	if _, err = m.Apply(plan); err == nil || !strings.Contains(err.Error(), "已回滚") {
		t.Fatal(err)
	}
	if !sameFiles(before, mustSnapshot(t, dir)) {
		t.Fatal("failed transaction changed saves")
	}
	if pending(dir) {
		t.Fatal("rollback left pending transaction")
	}
	backups, err := m.ListBackups(Crownless, dir)
	if err != nil || len(backups) != 1 {
		t.Fatalf("backup missing %v %v", backups, err)
	}
}

func TestInterruptedTransactionRecoveryAndTamperedBackup(t *testing.T) {
	m, dir := managerFixture(t)
	if err := m.Recover(Crownless, filepath.Join(t.TempDir(), "first-launch-not-created")); err != nil {
		t.Fatal(err)
	}
	before := fixtureFiles(Crownless, "desktop", stage(10001, 1))
	writeFixture(t, dir, before)
	tx := filepath.Join(dir, transactionName)
	pre := before[headquarters]
	writeFixture(t, tx, map[string][]byte{"before/" + headquarters: pre})
	j := journal{Schema: 1, Target: Crownless, ProfileKey: profileKey(Crownless, dir), Records: []transactionRecord{{Name: headquarters, Before: true, BeforeHash: digest(pre), After: true, AfterHash: digest([]byte("partial"))}, {Name: "new.sav", After: true, AfterHash: digest([]byte("new"))}}}
	if err := saveJournal(tx, j); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, dir, map[string][]byte{headquarters: []byte("partial"), "new.sav": []byte("new")})
	if err := m.Recover(Crownless, dir); err != nil {
		t.Fatal(err)
	}
	if !sameFiles(before, mustSnapshot(t, dir)) {
		t.Fatal("recovery did not restore preimages")
	}
	if err := m.Recover(Crownless, dir); err != nil {
		t.Fatal(err)
	}
	backup, err := m.createBackup(Crownless, dir, "test", before)
	if err != nil {
		t.Fatal(err)
	}
	_, path, err := m.readBackupRecord(Crownless, dir, backup.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 1
	if err = os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Restore(Crownless, dir, backup.ID); err == nil {
		t.Fatal("tampered backup accepted")
	}
	if !sameFiles(before, mustSnapshot(t, dir)) {
		t.Fatal("tampered backup changed original")
	}
}

func TestExportExcludesRuntimeResources(t *testing.T) {
	m, dir := managerFixture(t)
	files := fixtureFiles(Original, "desktop", stage(10001, 1))
	files["update.json"] = []byte("update identity")
	writeFixture(t, dir, files)
	writeFixture(t, filepath.Join(dir, "cache"), map[string][]byte{"resource.sav": []byte("resource")})
	writeFixture(t, filepath.Join(dir, "files"), map[string][]byte{"unrelated.dat": []byte("large resource")})
	out, err := m.Export(Original, dir)
	if err != nil {
		t.Fatal(err)
	}
	a, err := readArchive(out, false)
	if err != nil {
		t.Fatal(err)
	}
	if !sameFiles(files, a.files) {
		t.Fatal("original export did not match safe snapshot")
	}
	out, err = m.Export(Crownless, dir)
	if err != nil {
		t.Fatal(err)
	}
	a, err = readArchive(out, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.files[uuidFile]; ok {
		t.Fatal("Crownless export leaked device bound file")
	}
	if hqTarget(a.files[headquarters]) != Crownless {
		t.Fatal("Crownless export not sealed")
	}
	if !sameFiles(files, mustSnapshot(t, dir)) {
		t.Fatal("export mutated live files")
	}
}

func TestRecoveryValidatesAllPreimagesBeforeWriting(t *testing.T) {
	m, dir := managerFixture(t)
	files := fixtureFiles(Crownless, "desktop", stage(10001, 1))
	writeFixture(t, dir, files)
	tx := filepath.Join(dir, transactionName)
	writeFixture(t, tx, map[string][]byte{"before/" + headquarters: []byte("bad preimage"), "before/settings.cfg": files["settings.cfg"]})
	j := journal{Schema: 1, Target: Crownless, ProfileKey: profileKey(Crownless, dir), Records: []transactionRecord{{Name: "settings.cfg", Before: true, BeforeHash: digest(files["settings.cfg"])}, {Name: headquarters, Before: true, BeforeHash: digest(files[headquarters])}}}
	if err := saveJournal(tx, j); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, dir, map[string][]byte{"settings.cfg": []byte("partial new settings")})
	partial := mustSnapshot(t, dir)
	if err := m.Recover(Crownless, dir); err == nil {
		t.Fatal("corrupt preimage accepted")
	}
	if !sameFiles(partial, mustSnapshot(t, dir)) {
		t.Fatal("recovery modified files before validating all preimages")
	}
	if !pending(dir) {
		t.Fatal("failed recovery discarded evidence")
	}
}

func TestCommittedCrashRecoveryKeepsCompletedImport(t *testing.T) {
	m, dir := managerFixture(t)
	files := fixtureFiles(Crownless, "desktop", stage(10001, 3))
	writeFixture(t, dir, files)
	tx := filepath.Join(dir, transactionName)
	j := journal{Schema: 1, Target: Crownless, ProfileKey: profileKey(Crownless, dir), Committed: true, Records: []transactionRecord{{Name: headquarters, After: true, AfterHash: digest(files[headquarters])}}}
	if err := saveJournal(tx, j); err != nil {
		t.Fatal(err)
	}
	if err := m.Recover(Crownless, dir); err != nil {
		t.Fatal(err)
	}
	if pending(dir) || !sameFiles(files, mustSnapshot(t, dir)) {
		t.Fatal("committed transaction was rolled back or left pending")
	}
}

func craftedZIP(t *testing.T, names []string, contents [][]byte, mode os.FileMode) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for i, n := range names {
		h := &zip.FileHeader{Name: n, Method: zip.Store}
		h.SetMode(mode)
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(contents[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func TestStrictZIPRejectsUnsafeAndTamperedInputs(t *testing.T) {
	hq := fixtureFiles(Original, "source", stage(10001, 1))[headquarters]
	cases := map[string][]byte{"traversal": craftedZIP(t, []string{headquarters, "../outside.sav"}, [][]byte{hq, []byte("bad")}, 0600), "absolute": craftedZIP(t, []string{headquarters, "/evil.sav"}, [][]byte{hq, nil}, 0600), "nested-resource": craftedZIP(t, []string{headquarters, "external/cg.dat"}, [][]byte{hq, nil}, 0600), "backslash": craftedZIP(t, []string{headquarters, "files\\bad.dat"}, [][]byte{hq, nil}, 0600), "duplicate": craftedZIP(t, []string{headquarters, headquarters}, [][]byte{hq, hq}, 0600), "symlink": craftedZIP(t, []string{headquarters}, [][]byte{hq}, os.ModeSymlink|0777), "directory": craftedZIP(t, []string{headquarters, "files/"}, [][]byte{hq, nil}, os.ModeDir|0700)}
	for _, name := range []string{"NUL.sav", "CON.cfg", "com1.bak", "lpt9.dat", "settings.cfg."} {
		cases[name] = craftedZIP(t, []string{headquarters, name}, [][]byte{hq, nil}, 0600)
	}
	cases["case-alias"] = craftedZIP(t, []string{headquarters, "HEADQUARTER.SAV"}, [][]byte{hq, hq}, 0600)
	names := []string{headquarters}
	contents := [][]byte{hq}
	for i := 0; i < MaxEntries; i++ {
		names = append(names, fmt.Sprintf("sidecar%d.sav", i))
		contents = append(contents, nil)
	}
	cases["too-many-files"] = craftedZIP(t, names, contents, 0600)
	badHQ := append([]byte(nil), hq...)
	badHQ[len(badHQ)-1] ^= 1
	cases["hq-md5"] = craftedZIP(t, []string{headquarters}, [][]byte{badHQ}, 0600)
	crc := craftedZIP(t, []string{headquarters}, [][]byte{hq}, 0600)
	offset := 30 + len(headquarters)
	crc[offset] ^= 1
	cases["crc"] = crc
	local := craftedZIP(t, []string{headquarters}, [][]byte{hq}, 0600)
	local[30] = 'x'
	cases["local-name-mismatch"] = local
	oversized := craftedZIP(t, []string{headquarters}, [][]byte{hq}, 0600)
	cd := bytes.Index(oversized, []byte{'P', 'K', 1, 2})
	binary.LittleEndian.PutUint32(oversized[cd+24:], MaxFileSize+1)
	cases["claimed-size"] = oversized
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := readArchive(data, false); err == nil {
				t.Fatal("unsafe archive accepted")
			}
		})
	}
}

func TestSymlinksAreNeverTraversed(t *testing.T) {
	m, dir := managerFixture(t)
	writeFixture(t, dir, fixtureFiles(Crownless, "desktop", stage(10001, 1)))
	outside := filepath.Join(t.TempDir(), "do-not-touch.sav")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.sav")); err != nil {
		t.Skip(err)
	}
	if _, err := m.Export(Crownless, dir); err == nil {
		t.Fatal("symlink exported")
	}
	b, err := os.ReadFile(outside)
	if err != nil || string(b) != "outside" {
		t.Fatal("outside file changed")
	}
}

func TestRawHeadquartersImportRetainsSidecars(t *testing.T) {
	m, dir := managerFixture(t)
	before := fixtureFiles(Crownless, "desktop", stage(10001, 1))
	writeFixture(t, dir, before)
	hq := makeHQ(Original, "desktop", stage(10001, 3), encodedScalar(8, 19))
	plan, err := m.Preview(ImportRequest{Destination: Crownless, ProfileDir: dir, ZIP: hq})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Preview.FullArchive {
		t.Fatal("raw HQ identified as ZIP")
	}
	if _, err = m.Apply(plan); err != nil {
		t.Fatal(err)
	}
	after := mustSnapshot(t, dir)
	if !bytes.Equal(after["skin_stats.sav"], before["skin_stats.sav"]) {
		t.Fatal("partial import removed sidecars")
	}
}

func TestImportRequiresInitializedLocalIdentity(t *testing.T) {
	m, dir := managerFixture(t)
	incoming := zipFixture(t, fixtureFiles(Original, "another-device", stage(10001, 3)))
	if _, err := m.Preview(ImportRequest{Destination: Crownless, ProfileDir: dir, ZIP: incoming}); err == nil {
		t.Fatal("foreign identity imported before local initialization")
	}
	if len(mustSnapshot(t, dir)) != 0 {
		t.Fatal("failed preview wrote initial profile")
	}
}

func TestImportChecksRetainedFilesAgainstFinalLimits(t *testing.T) {
	m, dir := managerFixture(t)
	before := fixtureFiles(Crownless, "desktop", stage(10001, 1))
	for i := 0; len(before) < MaxEntries; i++ {
		before[fmt.Sprintf("kept%d.sav", i)] = []byte("kept")
	}
	writeFixture(t, dir, before)
	incoming := fixtureFiles(Crownless, "desktop", stage(10001, 3))
	incoming["additional.sav"] = []byte("new")
	if _, err := m.Preview(ImportRequest{Destination: Crownless, ProfileDir: dir, ZIP: zipFixture(t, incoming)}); err == nil {
		t.Fatal("allowed retained files plus incoming files to exceed limit")
	}
	if !sameFiles(before, mustSnapshot(t, dir)) {
		t.Fatal("oversized preview changed saves")
	}
}
