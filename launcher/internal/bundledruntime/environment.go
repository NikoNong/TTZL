package bundledruntime

import (
	"encoding/hex"
	"path/filepath"
	"strings"
)

// These switches were verified in Lunaria 2026.11.24 README's environment
// table and src/dvm/dvm.c, src/loader.c, src/arm.c and their tracing call sites.
// Absence disables presence-tested tracing; setting them to "0" would enable
// several of them. Host display/audio/PATH variables are preserved.
var disabledEnvironment = map[string]bool{
	"LUNARIA_DVM_TRACE": true, "LUNARIA_DVM_TRACE_CLASS": true, "LUNARIA_DVM_OUTTRACE": true,
	"LUNARIA_DVM_PROF": true, "LUNARIA_DVM_WAITDUMP": true, "LUNARIA_CALL_HISTO": true,
	"LUNARIA_HTTP_TRACE": true, "LUNARIA_HTTP_CLOSE_TRACE": true, "LUNARIA_SLICE_DETAIL": true,
	"LUNARIA_SVC_HISTO": true, "LUNARIA_A64_PCPROF": true, "LUNARIA_A64_PCPROF_EVERY": true,
	"LUNARIA_SCHED_DUMP": true, "LUNARIA_SCHED_DUMP_STACK": true, "LUNARIA_DUMP_LAST_SVC": true,
	"LUNARIA_JAVA_FRAME_PROF": true, "LUNARIA_OVERLAY_PROF": true, "LUNARIA_PROF_GIL": true, "LUNARIA_PROF_JAVA": true,
	"LUNARIA_DUMP_FRAME": true, "LUNARIA_SCREENSHOT_EVERY": true, "LUNARIA_DUMP_MODULES": true,
	"LUNARIA_BOOT_DUMP": true, "LUNARIA_FAULT_DUMP": true, "LUNARIA_UNIFORM_DUMP": true,
	"LUNARIA_UI_DUMP": true, "LUNARIA_UI_TRACE_GLPROC": true, "LUNARIA_UNSAFE_ALARM_DUMP_S": true,
	"LUNARIA_MAX_FRAMES": true, "LUNARIA_TOUCH_TEST": true, "LUNARIA_TOUCH_FRAME": true,
	"LUNARIA_TOUCH_HOLD": true, "LUNARIA_TOUCH_GAP": true, "LUNARIA_TOUCH_FIFO": true, "LUNARIA_TOUCH_DIAG": true,
	"LUNARIA_IME_TEST": true, "LUNARIA_UI_TEST": true, "LUNARIA_HEAP_SELFTEST": true,
	"LUNARIA_PLAY": true, "LUNARIA_PLAY_LOOP": true,
	"LUNARIA_CONF": true, "LUNARIA_DATA_ROOT": true, "LUNARIA_PROFILE": true, "LUNARIA_CACHE_DIR": true, "LUNARIA_DUMP_DIR": true,
	"LUNARIA_TTZL_SAVE_V296_COMPAT":   true,
	"LUNARIA_VERIFIED_PACKAGE_SHA256": true,
}

// Only the hash from the just-verified private APKS snapshot may select a
// content-addressed runtime cache. Never inherit a previous run's assertion.
func packageCacheEnvironment(environment []string, path, verifiedHash string) []string {
	clean := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		key, _, _ := strings.Cut(entry, "=")
		if !strings.EqualFold(key, "LUNARIA_VERIFIED_PACKAGE_SHA256") {
			clean = append(clean, entry)
		}
	}
	if strings.EqualFold(filepath.Ext(path), ".apks") {
		digest, err := hex.DecodeString(verifiedHash)
		if err == nil && len(digest) == 32 {
			clean = append(clean, "LUNARIA_VERIFIED_PACKAGE_SHA256="+hex.EncodeToString(digest))
		}
	}
	return clean
}

func compatibilityEnvironment(environment []string, verifiedAPKHash string) []string {
	value := "0"
	if verifiedAPKHash == "67beb3fc0783d908da71051b16fa2df8821e60ba28c3e9079add8cd9f9e7c947" {
		value = "1"
	}
	// Explicit zero also prevents an old per-game config from enabling this
	// version-specific correction for an unknown future APK. The runtime also
	// checks the exact native-library hash and original instructions.
	return append(environment, "LUNARIA_TTZL_SAVE_V296_COMPAT="+value)
}

func runtimeEnvironment(environment []string, dataDir string) []string {
	clean := make([]string, 0, len(environment)+3)
	for _, entry := range environment {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if disabledEnvironment[key] || strings.HasPrefix(key, "LUNARIA_TRACE_") {
			continue
		}
		clean = append(clean, entry)
	}
	// README and src/apk.c confirm these exact settings and env-over-config
	// precedence. CLI --data-root and --profile remain the launch authority.
	return append(clean, "LUNARIA_CONF="+filepath.Join(dataDir, "lunaria.conf"), "LUNARIA_CACHE_DIR="+filepath.Join(dataDir, "cache", "packages"), "LUNARIA_DUMP_DIR="+filepath.Join(dataDir, "screenshots"))
}
