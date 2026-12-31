package domain

// Setting types a plugin may declare in its manifest.
const (
	ConfigString     = "string"
	ConfigBoolean    = "boolean"
	ConfigInteger    = "integer"
	ConfigDuration   = "duration"
	ConfigStringList = "stringList"
	// ConfigCode is a multi-line string shown in a code editor.
	ConfigCode = "code"
	// ConfigList is a list of objects, each with the field's own Fields.
	ConfigList = "list"
)

// ConfigColumn describes one setting of a plugin.
type ConfigColumn struct {
	Key         string `json:"key" doc:"Name of the value in the settings object."`
	Type        string `json:"type" enum:"string,boolean,integer,duration,stringList,code,list" doc:"Kind of value, which also picks the editor."`
	Label       string `json:"label,omitempty" doc:"Shown next to the editor; the key when empty."`
	Description string `json:"description,omitempty" doc:"Help text."`
	Required    bool   `json:"required,omitempty" doc:"The value must be set and not empty."`
	Default     any    `json:"default,omitempty" doc:"Value used when none is stored."`
}

// ConfigField is a top-level setting; a list also describes its items.
type ConfigField struct {
	ConfigColumn
	Fields []ConfigColumn `json:"fields,omitempty" doc:"The fields of each item of a list."`
}

// ConfigSchema is the settings a plugin declares.
type ConfigSchema struct {
	Fields []ConfigField `json:"fields" doc:"The settings, in the order to show them."`
}

// PluginConfig is a plugin's settings: what it declares and what is set.
type PluginConfig struct {
	Declared ConfigSchema   `json:"schema" doc:"The settings the plugin declares; no fields when it has none."`
	Values   map[string]any `json:"values" doc:"The current values, with defaults filled in."`
}
