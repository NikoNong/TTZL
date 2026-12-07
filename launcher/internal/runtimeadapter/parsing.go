package runtimeadapter

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

func cleanOutput(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", errors.New("CLI output is not UTF-8; Windows code-page decoding is required (raw output is retained in command trace)")
	}
	return strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff")), nil
}

func parseLDList(raw string) ([]Instance, error) {
	raw, err := cleanOutput(raw)
	if err != nil {
		return nil, err
	}
	result := []Instance{}
	if raw == "" {
		return result, nil
	}
	r := csv.NewReader(strings.NewReader(raw))
	r.FieldsPerRecord = -1
	for line := 1; ; line++ {
		fields, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("LDPlayer list2 line %d: %w", line, err)
		}
		if len(fields) != 7 && len(fields) < 10 {
			return nil, fmt.Errorf("LDPlayer list2 line %d: expected 7 or at least 10 fields, got %d", line, len(fields))
		}
		index, err := strconv.Atoi(strings.TrimSpace(fields[0]))
		if err != nil || index < 0 || index > (65535-5555)/2 {
			return nil, fmt.Errorf("LDPlayer list2 line %d: invalid instance index %q", line, fields[0])
		}
		started := strings.TrimSpace(fields[4])
		if started != "0" && started != "1" {
			return nil, fmt.Errorf("LDPlayer list2 line %d: invalid Android state %q", line, started)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(fields[5]))
		if err != nil {
			return nil, fmt.Errorf("LDPlayer list2 line %d: invalid process ID", line)
		}
		result = append(result, Instance{Index: index, Name: fields[1], Running: pid > 0 || started == "1", AndroidReady: started == "1", Serial: net.JoinHostPort("127.0.0.1", strconv.Itoa(5555+index*2))})
	}
	return uniqueInstances(result)
}

func parseMuMuList(raw string) ([]Instance, error) {
	raw, err := cleanOutput(raw)
	if err != nil {
		return nil, err
	}
	if raw == "" {
		return nil, errors.New("MuMu info returned empty output")
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var value interface{}
	if err := dec.Decode(&value); err != nil {
		return nil, fmt.Errorf("invalid MuMu info JSON: %w", err)
	}
	var extra interface{}
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("unexpected text after MuMu info JSON")
	}
	result := []Instance{}
	var walk func(interface{}, string) error
	walk = func(value interface{}, key string) error {
		switch node := value.(type) {
		case []interface{}:
			for _, child := range node {
				if err := walk(child, ""); err != nil {
					return err
				}
			}
			return nil
		case map[string]interface{}:
			_, hasIndex := node["index"]
			_, keyErr := strconv.Atoi(key)
			if hasIndex || (key != "" && keyErr == nil) {
				instance, err := muMuInstance(node, key)
				if err != nil {
					return err
				}
				result = append(result, instance)
				return nil
			}
			if code, ok := node["error_code"]; ok && fmt.Sprint(code) != "0" {
				return fmt.Errorf("MuMu info error_code=%v: %v", code, node["error_msg"])
			}
			if len(node) == 0 {
				return nil
			}
			found := false
			for childKey, child := range node {
				_, numericErr := strconv.Atoi(childKey)
				if numericErr == nil || childKey == "data" || childKey == "instances" || childKey == "list" || childKey == "result" {
					if err := walk(child, childKey); err != nil {
						return err
					}
					found = true
				}
			}
			if !found {
				return errors.New("MuMu info JSON did not contain recognized instance records")
			}
			return nil
		default:
			return fmt.Errorf("unsupported MuMu info JSON value %T", value)
		}
	}
	if err := walk(value, ""); err != nil {
		return nil, err
	}
	return uniqueInstances(result)
}

func muMuInstance(node map[string]interface{}, key string) (Instance, error) {
	indexText := key
	if value, ok := node["index"]; ok {
		indexText = fmt.Sprint(value)
	}
	index, err := strconv.Atoi(indexText)
	if err != nil || index < 0 {
		return Instance{}, fmt.Errorf("invalid MuMu instance index %q", indexText)
	}
	name, _ := node["name"].(string)
	if name == "" {
		name = fmt.Sprintf("MuMu %d", index)
	}
	started, err := boolField(node, "is_android_started")
	if err != nil {
		return Instance{}, err
	}
	running, err := boolField(node, "is_process_started")
	if err != nil {
		return Instance{}, err
	}
	state, _ := node["player_state"].(string)
	instance := Instance{Index: index, Name: name, Running: running || started, AndroidReady: started && state == "start_finished"}
	for _, key := range []string{"error_code", "launch_err_code"} {
		if value, ok := node[key]; ok && fmt.Sprint(value) != "0" {
			instance.Error = fmt.Sprintf("%s=%v; %v", key, value, node["launch_err_msg"])
		}
	}
	if value, ok := node["adb_port"]; ok {
		port, err := strconv.Atoi(fmt.Sprint(value))
		if err != nil || port < 1 || port > 65535 {
			return Instance{}, fmt.Errorf("MuMu instance %d: invalid ADB port %v", index, value)
		}
		host, _ := node["adb_host_ip"].(string)
		if host != "" {
			instance.Serial = net.JoinHostPort(host, strconv.Itoa(port))
		}
	}
	return instance, nil
}

func boolField(node map[string]interface{}, key string) (bool, error) {
	value, ok := node[key]
	if !ok {
		return false, nil
	}
	switch value := value.(type) {
	case bool:
		return value, nil
	case string:
		if value == "true" || value == "1" {
			return true, nil
		}
		if value == "false" || value == "0" {
			return false, nil
		}
	case json.Number:
		if value == "1" {
			return true, nil
		}
		if value == "0" {
			return false, nil
		}
	}
	return false, fmt.Errorf("MuMu info has invalid %s value %v", key, value)
}

func uniqueInstances(instances []Instance) ([]Instance, error) {
	seen := make(map[int]bool)
	for _, instance := range instances {
		if seen[instance.Index] {
			return nil, fmt.Errorf("duplicate instance index %d", instance.Index)
		}
		seen[instance.Index] = true
	}
	sort.Slice(instances, func(i, j int) bool { return instances[i].Index < instances[j].Index })
	return instances, nil
}

func parseADBDevices(raw string) ([]Instance, error) {
	raw, err := cleanOutput(raw)
	if err != nil {
		return nil, err
	}
	instances := []Instance{}
	sawHeader := false
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "List of devices attached") {
			sawHeader = true
			continue
		}
		if strings.HasPrefix(line, "* daemon") {
			continue
		}
		fields := strings.Fields(line)
		if !sawHeader || len(fields) < 2 {
			return nil, fmt.Errorf("invalid ADB devices output: %s", line)
		}
		instance := Instance{Index: len(instances), Name: fields[0], Serial: fields[0], Running: fields[1] == "device"}
		if fields[1] != "device" {
			instance.Error = "ADB " + strings.Join(fields[1:], " ")
		}
		for _, field := range fields[2:] {
			if strings.HasPrefix(field, "model:") {
				instance.Name = strings.TrimPrefix(field, "model:") + " (" + fields[0] + ")"
			}
		}
		instances = append(instances, instance)
	}
	if !sawHeader {
		return nil, errors.New("ADB devices response has no device-list header")
	}
	return instances, nil
}
