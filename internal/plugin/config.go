package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sabadia/dlm-server/internal/domain"
)

// Settings limits.
const (
	maxConfigBytes  = 1 << 20
	maxConfigFields = 32
	maxConfigItems  = 200
	maxConfigString = 2000
	maxConfigCode   = 64 << 10
)

var configKeyRE = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,63}$`)

// reservedKey keeps settings from shadowing what every JavaScript object has.
var reservedKey = []string{"constructor", "prototype", "__proto__"}

func validateSchema(s *domain.ConfigSchema) error {
	if s == nil {
		return nil
	}
	if len(s.Fields) == 0 || len(s.Fields) > maxConfigFields {
		return fmt.Errorf("config needs 1 to %d fields", maxConfigFields)
	}
	seen := map[string]bool{}
	for _, f := range s.Fields {
		if err := validateColumn(f.ConfigColumn, seen, true); err != nil {
			return err
		}
		if f.Type != domain.ConfigList {
			if len(f.Fields) > 0 {
				return fmt.Errorf("config field %q: only a list has fields", f.Key)
			}
			continue
		}
		if f.Default != nil {
			return fmt.Errorf("config field %q: a list has no default", f.Key)
		}
		if len(f.Fields) == 0 || len(f.Fields) > maxConfigFields {
			return fmt.Errorf("config field %q: a list needs 1 to %d fields", f.Key, maxConfigFields)
		}
		inner := map[string]bool{}
		for _, c := range f.Fields {
			if err := validateColumn(c, inner, false); err != nil {
				return fmt.Errorf("config field %q: %w", f.Key, err)
			}
		}
	}
	return nil
}

func validateColumn(c domain.ConfigColumn, seen map[string]bool, lists bool) error {
	if !configKeyRE.MatchString(c.Key) || slices.Contains(reservedKey, c.Key) {
		return fmt.Errorf("config key %q must be letters, digits or _, starting with a letter", c.Key)
	}
	if seen[c.Key] {
		return fmt.Errorf("config key %q is declared twice", c.Key)
	}
	seen[c.Key] = true
	switch c.Type {
	case domain.ConfigString, domain.ConfigBoolean, domain.ConfigInteger, domain.ConfigDuration, domain.ConfigStringList, domain.ConfigCode:
	case domain.ConfigList:
		if !lists {
			return fmt.Errorf("config field %q: a list cannot hold a list", c.Key)
		}
		return nil
	default:
		return fmt.Errorf("config field %q: unknown type %q", c.Key, c.Type)
	}
	if c.Default != nil {
		if err := checkScalar(c, c.Default); err != nil {
			return fmt.Errorf("config field %q: default: %w", c.Key, err)
		}
	}
	return nil
}

// checkScalar checks a value (as decoded from JSON) against a non-list field.
func checkScalar(c domain.ConfigColumn, v any) error {
	switch c.Type {
	case domain.ConfigBoolean:
		if _, ok := v.(bool); !ok {
			return errors.New("must be true or false")
		}
	case domain.ConfigInteger:
		if n, ok := v.(float64); !ok || n != math.Trunc(n) || math.Abs(n) > 1<<53 {
			return errors.New("must be a whole number")
		}
	case domain.ConfigStringList:
		list, ok := v.([]any)
		if !ok || len(list) > maxConfigItems {
			return fmt.Errorf("must be a list of at most %d texts", maxConfigItems)
		}
		for _, x := range list {
			if s, ok := x.(string); !ok || strings.TrimSpace(s) == "" || len(s) > maxConfigString {
				return fmt.Errorf("each entry must be a text of 1 to %d bytes", maxConfigString)
			}
		}
	default:
		s, ok := v.(string)
		limit := maxConfigString
		if c.Type == domain.ConfigCode {
			limit = maxConfigCode
		}
		if !ok || len(s) > limit {
			return fmt.Errorf("must be a text of at most %d bytes", limit)
		}
		if c.Type == domain.ConfigDuration && s != "" {
			if d, err := time.ParseDuration(s); err != nil || d <= 0 {
				return fmt.Errorf("%q is not a duration such as 30s", s)
			}
		}
	}
	return nil
}

func isEmpty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		return len(x) == 0
	}
	return false
}

// configError is a refused value; path locates it, such as "rules.0.script".
func configError(path, format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	return domain.InvalidArgumentCode("plugin.config_invalid", map[string]string{"path": path, "reason": msg}, "plugin settings: %s: %s", path, msg)
}

// validateValues checks values a user wants to store.
func validateValues(s *domain.ConfigSchema, values map[string]any) error {
	cols := make([]domain.ConfigColumn, len(s.Fields))
	nested := map[string][]domain.ConfigColumn{}
	for i, f := range s.Fields {
		cols[i] = f.ConfigColumn
		nested[f.Key] = f.Fields
	}
	return validateObject("", cols, nested, values)
}

func validateObject(prefix string, cols []domain.ConfigColumn, nested map[string][]domain.ConfigColumn, values map[string]any) error {
	known := map[string]bool{}
	for _, c := range cols {
		known[c.Key] = true
		path := prefix + c.Key
		v, set := values[c.Key]
		if !set || v == nil {
			if c.Required && c.Default == nil {
				return configError(path, "is required")
			}
			continue
		}
		if c.Required && isEmpty(v) {
			return configError(path, "is required")
		}
		if c.Type != domain.ConfigList {
			if err := checkScalar(c, v); err != nil {
				return configError(path, "%v", err)
			}
			continue
		}
		list, ok := v.([]any)
		if !ok || len(list) > maxConfigItems {
			return configError(path, "must be a list of at most %d items", maxConfigItems)
		}
		for n, item := range list {
			obj, ok := item.(map[string]any)
			if !ok {
				return configError(fmt.Sprintf("%s.%d", path, n), "must be an object")
			}
			if err := validateObject(fmt.Sprintf("%s.%d.", path, n), nested[c.Key], nil, obj); err != nil {
				return err
			}
		}
	}
	for k := range values {
		if !known[k] {
			return configError(prefix+k, "is not a setting of this plugin")
		}
	}
	return nil
}

// normalizeValues fits stored values to the schema of the running version:
// defaults are filled in, and values it no longer declares or accepts are
// left out, so an upgrade never stops a plugin from starting.
func normalizeValues(s *domain.ConfigSchema, values map[string]any) map[string]any {
	out := map[string]any{}
	if s == nil {
		return out
	}
	for _, f := range s.Fields {
		if f.Type != domain.ConfigList {
			normalizeColumn(out, f.ConfigColumn, values)
			continue
		}
		items := []any{}
		list, _ := values[f.Key].([]any)
		for _, x := range list {
			obj, ok := x.(map[string]any)
			if !ok {
				continue
			}
			item := map[string]any{}
			for _, c := range f.Fields {
				normalizeColumn(item, c, obj)
			}
			items = append(items, item)
		}
		out[f.Key] = items
	}
	return out
}

func normalizeColumn(out map[string]any, c domain.ConfigColumn, values map[string]any) {
	if v, ok := values[c.Key]; ok && v != nil && checkScalar(c, v) == nil {
		out[c.Key] = v
		return
	}
	if c.Default != nil {
		out[c.Key] = c.Default
	}
}

func (m *Manager) configFile(name string) string {
	return filepath.Join(m.opts.Dir, ".data", name+".config.json")
}

// readValues returns the stored values; none when nothing was saved.
func (m *Manager) readValues(name string) (map[string]any, error) {
	data, err := os.ReadFile(m.configFile(name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil //nolint:nilnil // nothing stored is not an error
	}
	if err != nil {
		return nil, fmt.Errorf("plugin: read settings: %w", err)
	}
	var v map[string]any
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("plugin: the stored settings are damaged: %w", err)
	}
	return v, nil
}

func (m *Manager) configJSON(name string, s *domain.ConfigSchema) ([]byte, error) {
	if s == nil {
		return nil, nil
	}
	v, err := m.readValues(name)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(normalizeValues(s, v))
	if err != nil {
		return nil, fmt.Errorf("plugin: encode settings: %w", err)
	}
	return data, nil
}

// Config returns a plugin's settings.
func (m *Manager) Config(_ context.Context, name string) (*domain.PluginConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	e, ok := m.entries[name]
	if !ok {
		return nil, domain.NotFound("plugin", name)
	}
	return m.config(e)
}

func (m *Manager) config(e *entry) (*domain.PluginConfig, error) {
	out := &domain.PluginConfig{Declared: domain.ConfigSchema{Fields: []domain.ConfigField{}}, Values: map[string]any{}}
	if e.man == nil || e.man.Config == nil {
		return out, nil
	}
	v, err := m.readValues(e.rec.Name)
	if err != nil {
		return nil, err
	}
	out.Declared, out.Values = *e.man.Config, normalizeValues(e.man.Config, v)
	return out, nil
}

// SetConfig replaces a plugin's settings and restarts it, so that the script
// sees them.
func (m *Manager) SetConfig(ctx context.Context, name string, values map[string]any) (*domain.PluginConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[name]
	if !ok {
		return nil, domain.NotFound("plugin", name)
	}
	if e.man == nil || e.man.Config == nil {
		return nil, configError(name, "the plugin declares no settings")
	}
	if err := validateValues(e.man.Config, values); err != nil {
		return nil, err
	}
	data, err := json.Marshal(values)
	if err != nil {
		return nil, fmt.Errorf("plugin: encode settings: %w", err)
	}
	if len(data) > maxConfigBytes {
		return nil, configError(name, "the settings are larger than %d bytes", maxConfigBytes)
	}
	if err := writePrivate(m.configFile(name), data); err != nil {
		return nil, fmt.Errorf("plugin: save settings: %w", err)
	}
	m.start(ctx, e)
	return m.config(e)
}
