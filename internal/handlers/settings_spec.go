package handlers

// fieldKind is how a setting is edited.
type fieldKind string

const (
	kindBool     fieldKind = "bool"
	kindInt      fieldKind = "int"
	kindText     fieldKind = "text"
	kindTextarea fieldKind = "textarea"
	kindSelect   fieldKind = "select"
)

// choice is one option of a select.
type choice struct {
	Value any // what the engine stores (int or string)
	Label string
}

// settingField is one engine setting as the UI shows it.
type settingField struct {
	Key   string // the engine's name for it
	Label string
	Help  string
	Kind  fieldKind
	// Int fields: shown value range and unit; the engine stores shown*Scale.
	Min, Max, Scale int64
	Unit            string
	// OrZero allows 0, meaning off, below Min.
	OrZero bool
	// Invert shows a Disable* field as the thing it enables.
	Invert  bool
	Choices []choice
	// Check validates a text field (trimmed); nil accepts anything.
	Check func(string) error
}

// settingsSection is one page of engine settings.
type settingsSection struct {
	ID, Title, Icon, Intro string
	Fields                 []settingField
}
