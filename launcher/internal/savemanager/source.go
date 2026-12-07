package savemanager

import (
	"errors"
	"strings"
)

// Crownless identity is not inferred from the external filename. Legacy saves
// may still use EASY, so recognized extension records and Crownless sidecars
// also make the archive ineligible for a direct original import.
func identifySource(files map[string][]byte) (Target, error) {
	result := hqTarget(files[headquarters])
	for name, b := range files {
		if strings.HasPrefix(strings.ToLower(name), "crownless_") && !strings.EqualFold(name, "crownless_test_reset149.cfg") {
			result = Crownless
		}
		if (strings.HasSuffix(strings.ToLower(name), ".sav") || strings.HasSuffix(strings.ToLower(name), ".bak")) && isHQ(b) && hqTarget(b) == Crownless {
			result = Crownless
		}
	}
	for _, name := range []string{headquarters, headquartersBackup, "other.sav"} {
		b, ok := files[name]
		if !ok {
			continue
		}
		if isHQ(b) && hqTarget(b) == Crownless {
			result = Crownless
		}
		if checkHQ(b) != nil {
			continue
		} // Existing import rules repair a damaged BAK.
		has, err := hasProgression(b[28:], 0)
		if err != nil {
			return "", err
		}
		if has {
			result = Crownless
		}
	}
	return result, nil
}

func originalImportReference(files map[string][]byte) error {
	source, err := identifySource(files)
	if err != nil {
		return err
	}
	if source != Original {
		return errors.New("所选存档含 Crownless 格式、人物扩展或测试标记，不能完整导入原版；请使用只同步进度")
	}
	for name := range files {
		if strings.HasPrefix(strings.ToLower(name), "crownless_") {
			return errors.New("所选原版存档混有 Crownless 附档，请重新从原版导出完整 ZIP")
		}
	}
	main := files[headquarters]
	if err = checkHQ(main); err != nil {
		return err
	}
	root, err := fields(main[28:])
	if err != nil {
		return err
	}
	if _, err = single(root, 1, 2, true); err != nil {
		return err
	}
	if _, err = single(root, 2, 2, true); err != nil {
		return err
	}
	id, err := deviceID(main)
	if err != nil {
		return err
	}
	if u := uuid(files[uuidFile]); u == "" || u != id {
		return errors.New("原版存档的设备记录不完整，请从原版重新导出完整 ZIP")
	}
	return nil
}
