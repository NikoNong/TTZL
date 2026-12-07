package savemanager

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"strings"
)

type Catalog string

const (
	Catalog11181 Catalog = "purgatory-11.18.1"
	Catalog296   Catalog = "ttzl-2.9.6"
)

type catalogRow struct{ follow, chapters []int }
type progressCatalog struct {
	all  []int
	rows map[int]catalogRow
}

func selectCatalog(id Catalog) (progressCatalog, error) {
	switch id {
	case Catalog11181:
		return catalog11181, nil
	case Catalog296:
		return catalog296, nil
	default:
		return progressCatalog{}, errors.New("请选择与原版底档对应的已验证版本；不能从 ZIP 存档头判断原版版本")
	}
}

type stageRecords struct {
	order []int
	stars map[int]int
	raw   map[int][]byte
}

func stages(progress []field) (stageRecords, error) {
	r := stageRecords{stars: map[int]int{}, raw: map[int][]byte{}}
	for _, f := range progress {
		if f.number != 2 {
			continue
		}
		if f.wire != 2 {
			return r, invalidFormat()
		}
		entry, err := fields(f.body)
		if err != nil {
			return r, err
		}
		id, err := single(entry, 1, 0, true)
		if err != nil {
			return r, err
		}
		star, err := single(entry, 2, 0, false)
		if err != nil {
			return r, err
		}
		var value uint64
		if star != nil {
			value = star.value
		}
		if id.value < 1 || id.value > 0x7fffffff || value > 3 {
			return r, invalidFormat()
		}
		n := int(id.value)
		if _, ok := r.stars[n]; ok {
			return r, invalidFormat()
		}
		r.order = append(r.order, n)
		r.stars[n] = int(value)
		r.raw[n] = f.raw
	}
	return r, nil
}
func stage(id, stars int) []byte {
	return encodedBytes(2, append(encodedScalar(1, uint64(id)), encodedScalar(2, uint64(stars))...))
}
func scalars(fs []field, n int) (map[int]bool, error) {
	r := map[int]bool{}
	for _, f := range fs {
		if f.number != n {
			continue
		}
		switch f.wire {
		case 0:
			if f.value > 0x7fffffff {
				return nil, invalidFormat()
			}
			r[int(f.value)] = true
		case 2:
			for at := 0; at < len(f.body); {
				v, err := readVarint(f.body, &at)
				if err != nil {
					return nil, err
				}
				if v > 0x7fffffff {
					return nil, invalidFormat()
				}
				r[int(v)] = true
			}
		default:
			return nil, invalidFormat()
		}
	}
	return r, nil
}

func stockReference(files map[string][]byte) error {
	for name := range files {
		if strings.HasPrefix(name, "crownless_") {
			return errors.New("底档是 Crownless 存档，请另选对应原版刚导出的完整存档")
		}
	}
	for _, name := range []string{headquarters, headquartersBackup} {
		b, ok := files[name]
		if !ok {
			continue
		}
		if err := checkHQ(b); err != nil {
			return err
		}
		if hqTarget(b) != Original || binary.LittleEndian.Uint32(b[4:]) != 117 {
			return errors.New("底档必须是受支持原版导出的完整存档")
		}
		has, err := hasProgression(b[28:], 0)
		if err != nil {
			return err
		}
		if has {
			return errors.New("底档含 Crownless 人物扩展，不能作为原版底档")
		}
	}
	id, err := deviceID(files[headquarters])
	if err != nil {
		return err
	}
	if u := uuid(files[uuidFile]); u == "" || u != id {
		return errors.New("原版底档设备记录不完整，请从原版重新导出完整 ZIP")
	}
	return nil
}

// mergeOriginal ports OriginalProgress150.convert's merge rules, with an extra
// preservation guarantee for unknown fields in an existing target stage record.
// The 2.9.6 catalog additionally excludes audited stage IDs with changed meanings.
func mergeOriginal(source, original []byte, catalogID Catalog) ([]byte, MergeSummary, error) {
	var result MergeSummary
	catalog, err := selectCatalog(catalogID)
	if err != nil {
		return nil, result, err
	}
	src, err := readArchive(source, false)
	if err != nil {
		return nil, result, err
	}
	stock, err := readArchive(original, false)
	if err != nil {
		return nil, result, err
	}
	if _, ok := src.files[testProfile]; ok {
		return nil, result, errors.New("个人全解锁测试档不能导回原版，请选择正常游玩的存档")
	}
	if err = stockReference(stock.files); err != nil {
		return nil, result, err
	}
	srcRoot, err := fields(src.files[headquarters][28:])
	if err != nil {
		return nil, result, err
	}
	stockHQ := stock.files[headquarters]
	dstRoot, err := fields(stockHQ[28:])
	if err != nil {
		return nil, result, err
	}
	if _, err = single(dstRoot, 1, 2, true); err != nil {
		return nil, result, err
	}
	sp, err := single(srcRoot, 2, 2, true)
	if err != nil {
		return nil, result, err
	}
	dp, err := single(dstRoot, 2, 2, true)
	if err != nil {
		return nil, result, err
	}
	from, err := fields(sp.body)
	if err != nil {
		return nil, result, err
	}
	to, err := fields(dp.body)
	if err != nil {
		return nil, result, err
	}
	incoming, err := stages(from)
	if err != nil {
		return nil, result, err
	}
	base, err := stages(to)
	if err != nil {
		return nil, result, err
	}
	all := map[int]bool{}
	for _, n := range catalog.all {
		all[n] = true
	}
	for n := range base.stars {
		if !all[n] {
			return nil, result, errors.New("原版底档含所选版本未收录的关卡，请核对版本和底档来源")
		}
	}
	chapters, err := scalars(to, 3)
	if err != nil {
		return nil, result, err
	}
	extra := map[int]bool{}
	for _, id := range incoming.order {
		stars := incoming.stars[id]
		row, ok := catalog.rows[id]
		if !ok {
			result.Ignored++
			continue
		}
		if stars == 0 {
			continue
		}
		old, exists := base.stars[id]
		if !exists || stars > old {
			if exists {
				result.Improved++
			} else {
				result.Added++
				base.order = append(base.order, id)
			}
			base.stars[id] = stars
			if exists {
				previous, parseErr := fields(base.raw[id])
				if parseErr != nil {
					return nil, result, parseErr
				}
				entry, parseErr := fields(previous[0].body)
				if parseErr != nil {
					return nil, result, parseErr
				}
				base.raw[id] = encodedBytes(2, replaceFields(entry, 2, [][]byte{encodedScalar(2, uint64(stars))}))
			} else {
				base.raw[id] = stage(id, stars)
			}
		}
		for _, next := range row.follow {
			if _, ok := base.stars[next]; !ok {
				base.order = append(base.order, next)
				base.stars[next] = 0
				base.raw[next] = stage(next, 0)
				result.Unlocked++
			}
		}
		for _, ch := range row.chapters {
			if !chapters[ch] {
				extra[ch] = true
			}
		}
	}
	result.Chapters = len(extra)
	result.Changed = result.Added+result.Improved+result.Unlocked+result.Chapters > 0
	if !result.Changed {
		return append([]byte(nil), original...), result, nil
	}
	raw := make([][]byte, 0, len(base.order))
	for _, id := range base.order {
		raw = append(raw, base.raw[id])
	}
	progress := replaceFields(to, 2, raw)
	extraIDs := make([]int, 0, len(extra))
	for id := range extra {
		extraIDs = append(extraIDs, id)
	}
	sort.Ints(extraIDs)
	for _, id := range extraIDs {
		progress = append(progress, encodedScalar(3, uint64(id))...)
	}
	root := replaceFields(dstRoot, 2, [][]byte{encodedBytes(2, progress)})
	output := rebuildHQ(stockHQ, root, Original)
	if err = checkHQ(output); err != nil {
		return nil, result, err
	}
	after, err := fields(root)
	if err != nil {
		return nil, result, err
	}
	if !bytes.Equal(replaceFields(dstRoot, 2, nil), replaceFields(after, 2, nil)) {
		return nil, result, invalidFormat()
	}
	strip := func(fs []field) []byte {
		var b []byte
		for _, f := range fs {
			if f.number != 2 && f.number != 3 {
				b = append(b, f.raw...)
			}
		}
		return b
	}
	afterProgress, err := fields(progress)
	if err != nil {
		return nil, result, err
	}
	if !bytes.Equal(strip(to), strip(afterProgress)) {
		return nil, result, invalidFormat()
	}
	stock.files[headquarters] = output
	stock.files[headquartersBackup] = output
	out, err := writeZIP(stock.files, "Purgatory compatible progress; stock assets preserved")
	return out, result, err
}

func mergeSummary(m MergeSummary) string {
	if !m.Changed {
		return "原版已包含所有可同步的关卡进度，无需导入。"
	}
	return fmt.Sprintf("新增通关 %d，提升星数 %d，解锁后续关卡 %d，开放章节 %d，跳过不兼容关卡 %d。人物、装备、资源、养成与领奖记录保留原版底档。", m.Added, m.Improved, m.Unlocked, m.Chapters, m.Ignored)
}
