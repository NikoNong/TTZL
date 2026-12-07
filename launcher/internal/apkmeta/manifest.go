package apkmeta

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const androidNS = "http://schemas.android.com/apk/res/android"

type attribute struct{ namespace, name, value string }
type elementName struct{ namespace, name string }

type component struct {
	name    string
	enabled bool
}

type intentFilter struct{ main, launcher, leanback bool }

type manifestState struct {
	info              Info
	stack             []elementName
	nodes             int
	rootSeen          bool
	rootClosed        bool
	sdkSeen           bool
	applicationSeen   bool
	applicationActive bool
	component         *component
	filter            *intentFilter
	leanback          string
}

func parseManifest(data []byte) (*Info, error) {
	if len(data) == 0 || len(data) > maxManifestSize {
		return nil, errors.New("empty or oversized manifest")
	}
	state := &manifestState{}
	var err error
	if len(data) >= 2 && data[0] == 3 && data[1] == 0 {
		err = parseAXML(data, state)
	} else {
		err = parseTextXML(data, state)
	}
	if err != nil {
		return nil, err
	}
	if !state.rootSeen || !state.rootClosed || len(state.stack) != 0 {
		return nil, errors.New("manifest root is missing or incomplete")
	}
	if !validPackage(state.info.Package) {
		return nil, errors.New("invalid manifest package name")
	}
	if !state.sdkSeen {
		state.info.MinSDK, state.info.TargetSDK = 1, 1
	}
	if state.info.LaunchActivity == "" {
		state.info.LaunchActivity = state.leanback
	}
	return &state.info, nil
}

func parseTextXML(data []byte, state *manifestState) error {
	// A UTF-8 BOM is permitted in the plain XML form.
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	decoder := xml.NewDecoder(bytes.NewReader(data))
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch token := token.(type) {
		case xml.StartElement:
			attrs := make([]attribute, 0, len(token.Attr))
			for _, a := range token.Attr {
				attrs = append(attrs, attribute{a.Name.Space, a.Name.Local, a.Value})
			}
			if err := state.start(elementName{token.Name.Space, token.Name.Local}, attrs); err != nil {
				return err
			}
		case xml.EndElement:
			if err := state.end(elementName{token.Name.Space, token.Name.Local}); err != nil {
				return err
			}
		case xml.Directive:
			return errors.New("XML declarations such as DOCTYPE are unsupported")
		case xml.CharData:
			if len(state.stack) == 0 && len(bytes.TrimSpace(token)) != 0 {
				return errors.New("text outside manifest root")
			}
		}
	}
}

func (s *manifestState) start(name elementName, attrs []attribute) error {
	s.nodes++
	if s.nodes > 100000 || len(s.stack) >= 256 || len(attrs) > 1024 {
		return errors.New("manifest structure exceeds parser limits")
	}
	values := make(map[elementName]string, len(attrs))
	for _, attr := range attrs {
		key := elementName{attr.namespace, attr.name}
		if _, exists := values[key]; exists {
			return fmt.Errorf("duplicate manifest attribute %s", attr.name)
		}
		values[key] = attr.value
	}
	android := func(name string) string { return values[elementName{androidNS, name}] }
	depth := len(s.stack)
	if depth == 0 {
		if s.rootSeen || name != (elementName{"", "manifest"}) {
			return errors.New("expected one manifest root element")
		}
		s.rootSeen = true
		s.info.Package = values[elementName{"", "package"}]
		s.info.Split, s.info.SplitPresent = values[elementName{"", "split"}]
		s.info.ConfigForSplit = android("configForSplit")
		s.info.SplitRequired = android("isSplitRequired") == "true" || android("isSplitRequired") == "1"

		s.info.VersionName = android("versionName")
		code, err := optionalNumber(android("versionCode"), 0)
		if err != nil {
			return fmt.Errorf("versionCode: %w", err)
		}
		major, err := optionalNumber(android("versionCodeMajor"), 0)
		if err != nil {
			return fmt.Errorf("versionCodeMajor: %w", err)
		}
		s.info.VersionCode = uint64(major)<<32 | uint64(code)
	}
	if name.namespace == "" {
		switch {
		case depth == 1 && name.name == "uses-split":
			s.info.UsesSplits = append(s.info.UsesSplits, android("name"))
		case depth == 1 && name.name == "uses-sdk":
			if s.sdkSeen {
				return errors.New("duplicate uses-sdk element")
			}
			s.sdkSeen = true
			min, err := optionalNumber(android("minSdkVersion"), 1)
			if err != nil {
				return fmt.Errorf("minSdkVersion: %w", err)
			}
			target, err := optionalNumber(android("targetSdkVersion"), min)
			if err != nil {
				return fmt.Errorf("targetSdkVersion: %w", err)
			}
			s.info.MinSDK, s.info.TargetSDK = min, target
		case depth == 1 && name.name == "application":
			if s.applicationSeen {
				return errors.New("duplicate application element")
			}
			s.applicationSeen = true
			s.applicationActive = android("enabled") != "false" && android("enabled") != "0"
		case depth == 2 && s.stack[1] == (elementName{"", "application"}) && (name.name == "activity" || name.name == "activity-alias"):
			s.component = &component{name: android("name"), enabled: s.applicationActive && android("enabled") != "false" && android("enabled") != "0"}
		case depth == 3 && s.component != nil && name.name == "intent-filter":
			s.filter = &intentFilter{}
		case depth == 4 && s.filter != nil && name.name == "action":
			s.filter.main = s.filter.main || android("name") == "android.intent.action.MAIN"
		case depth == 4 && s.filter != nil && name.name == "category":
			s.filter.launcher = s.filter.launcher || android("name") == "android.intent.category.LAUNCHER"
			s.filter.leanback = s.filter.leanback || android("name") == "android.intent.category.LEANBACK_LAUNCHER"
		}
	}
	s.stack = append(s.stack, name)
	return nil
}

func (s *manifestState) end(name elementName) error {
	depth := len(s.stack)
	if depth == 0 || s.stack[depth-1] != name {
		return errors.New("mismatched manifest end element")
	}
	if depth == 4 && name == (elementName{"", "intent-filter"}) && s.filter != nil {
		if s.component != nil && s.component.enabled && s.component.name != "" && s.filter.main {
			activity := resolveActivity(s.info.Package, s.component.name)
			if s.filter.launcher && s.info.LaunchActivity == "" {
				s.info.LaunchActivity = activity
			}
			if s.filter.leanback && s.leanback == "" {
				s.leanback = activity
			}
		}
		s.filter = nil
	}
	if depth == 3 && name.namespace == "" && (name.name == "activity" || name.name == "activity-alias") {
		s.component = nil
	}
	s.stack = s.stack[:depth-1]
	if depth == 1 {
		s.rootClosed = true
	}
	return nil
}

func optionalNumber(value string, fallback uint32) (uint32, error) {
	if value == "" {
		return fallback, nil
	}
	base := 10
	if strings.HasPrefix(value, "0x") || strings.HasPrefix(value, "0X") {
		base, value = 16, value[2:]
	}
	n, err := strconv.ParseUint(value, base, 32)
	if err != nil {
		return 0, fmt.Errorf("expected a numeric 32-bit value, got %q (resource references and SDK codenames are unsupported)", value)
	}
	return uint32(n), nil
}

func validPackage(pkg string) bool {
	if len(pkg) == 0 || len(pkg) > 255 {
		return false
	}
	for _, part := range strings.Split(pkg, ".") {
		if len(part) == 0 {
			return false
		}
		for i, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || i > 0 && c >= '0' && c <= '9') {
				return false
			}
		}
	}
	return true
}

func resolveActivity(pkg, activity string) string {
	if strings.HasPrefix(activity, ".") {
		return pkg + activity
	}
	if !strings.Contains(activity, ".") {
		return pkg + "." + activity
	}
	return activity
}
