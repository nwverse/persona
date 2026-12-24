package claude

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// ReadSettingsMap reads a Claude settings JSON object into a generic map. A missing file yields an
// empty (non-nil) map so callers can distinguish "no file" from a file holding JSON null. A
// present but invalid document is returned as an error tagged with its path. This is the pure
// read/decode core behind the node root's readSettingsFile wrapper; the file IO stays here because
// it is a leaf read.
func ReadSettingsMap(path string) (map[string]any, error) {
	raw := map[string]any{}
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &raw); err != nil {
			return nil, fmt.Errorf("%s is not valid JSON: %w", path, err)
		}
	}
	return raw, nil
}

// SettingMapValue returns key's value in a generic settings map (nil when unset). A dotted key is
// one inside a nested object (e.g. "env.ANTHROPIC_MODEL"). It is the pure lookup core behind the
// node root's settingValue helper, which several launcher/model callers use.
func SettingMapValue(raw map[string]any, key string) any {
	if obj, leaf, nested := strings.Cut(key, "."); nested {
		m, _ := raw[obj].(map[string]any)
		return m[leaf]
	}
	return raw[key]
}
