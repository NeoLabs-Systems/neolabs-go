package agent

// Element is one piece of chat UI from the closed catalog below. Clients render
// only these types and ignore any other, so a model can never inject markup.
// The JSON shape is the contract with neolabs_flutter's assistant widgets.
type Element struct {
	Type string `json:"type"`
	// ID names an interactive element (choices, form) so its answer can be
	// matched to the question.
	ID    string `json:"id,omitempty"`
	Title string `json:"title,omitempty"`
	Note  string `json:"note,omitempty"`

	// stats
	Stats []Stat `json:"stats,omitempty"`
	// table
	Columns []string   `json:"columns,omitempty"`
	Rows    [][]string `json:"rows,omitempty"`
	// chart: bar or line over Labels; each series has one value per label.
	Chart  string   `json:"chart,omitempty"`
	Labels []string `json:"labels,omitempty"`
	Series []Series `json:"series,omitempty"`
	Unit   string   `json:"unit,omitempty"`
	// choices
	Options []Option `json:"options,omitempty"`
	Multi   bool     `json:"multi,omitempty"`
	// form
	Fields []Field `json:"fields,omitempty"`
	Submit string  `json:"submit,omitempty"`
	// secret: a value shown once with a copy button.
	Value string `json:"value,omitempty"`
	// link: an in-app destination the client knows ("keys", "keys/<id>").
	Target string `json:"target,omitempty"`
	// facts: label/value lines (a created object's settings).
	Facts []Row `json:"facts,omitempty"`
}

// Stat is one KPI tile.
type Stat struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Hint  string `json:"hint,omitempty"`
}

// Series is one line or bar set of a chart.
type Series struct {
	Name   string    `json:"name"`
	Values []float64 `json:"values"`
}

// Option is one choice.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
	Hint  string `json:"hint,omitempty"`
}

// Field is one form input: text, number, toggle, select or multiselect.
type Field struct {
	Name     string   `json:"name"`
	Label    string   `json:"label"`
	Kind     string   `json:"kind"`
	Value    any      `json:"value,omitempty"`
	Options  []Option `json:"options,omitempty"`
	Hint     string   `json:"hint,omitempty"`
	Required bool     `json:"required,omitempty"`
}

// StatsUI is a row of KPI tiles.
func StatsUI(title string, stats ...Stat) Element {
	return Element{Type: "stats", Title: title, Stats: stats}
}

// TableUI is a compact table.
func TableUI(title string, columns []string, rows [][]string) Element {
	return Element{Type: "table", Title: title, Columns: columns, Rows: rows}
}

// ChartUI is a bar ("bar") or line ("line") chart.
func ChartUI(kind, title, unit string, labels []string, series ...Series) Element {
	return Element{Type: "chart", Chart: kind, Title: title, Unit: unit, Labels: labels, Series: series}
}

// SecretUI shows a value once with a copy button; it never reaches the model.
func SecretUI(title, value, note string) Element {
	return Element{Type: "secret", Title: title, Value: value, Note: note}
}

// LinkUI is a button that opens an in-app destination.
func LinkUI(title, target string) Element {
	return Element{Type: "link", Title: title, Target: target}
}

// FactsUI lists label/value lines.
func FactsUI(title string, facts ...Row) Element {
	return Element{Type: "facts", Title: title, Facts: facts}
}
