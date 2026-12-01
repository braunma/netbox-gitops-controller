// SPDX-License-Identifier: Apache-2.0

package drift

import (
	"fmt"
	"sort"
	"strings"
)

// section is one group of findings in a report.
type section struct {
	title    string
	findings []Finding
}

// sections groups the findings by what a reader has to do with them.
func (r *Report) sections(written bool) []section {
	var record, failed, decide, adopt, other []Finding
	for _, f := range r.Findings {
		switch {
		case f.Class == Changed && f.NotWritten != "":
			failed = append(failed, f)
		case f.Class == Changed:
			record = append(record, f)
		case f.Class == Conflict, f.Class == Deleted, f.Class == Untagged:
			decide = append(decide, f)
		case f.Class == Unmanaged:
			adopt = append(adopt, f)
		default:
			other = append(other, f)
		}
	}
	recordTitle := "To record in the YAML"
	if written {
		recordTitle = "Recorded in the YAML"
	}
	var out []section
	for _, s := range []section{
		{recordTitle, record},
		{"Could not be written — change by hand", failed},
		{"Needs a decision", decide},
		{"Not declared", adopt},
		{"Not handled by the detector — check by hand", other},
	} {
		if len(s.findings) > 0 {
			out = append(out, s)
		}
	}
	return out
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// headline is the report's first line.
func (r *Report) headline() string {
	since := "the start of the change log"
	if !r.From.IsZero() {
		since = r.From.Format("2006-01-02")
	}
	if r.Entries == 0 {
		return fmt.Sprintf("No drift: nobody but the controller (%s) changed NetBox since %s.",
			strings.Join(r.Controllers, ", "), since)
	}
	if !r.Drift() && len(r.Lost) > 0 {
		return fmt.Sprintf("No drift left: %s by people since %s, but a sync replaced %s before it was recorded (listed below).",
			plural(r.Entries, "change", "changes"), since, plural(len(r.Lost), "value", "values"))
	}
	if !r.Drift() {
		return fmt.Sprintf("No drift: %s by people since %s, and the YAML holds all of it.",
			plural(r.Entries, "change", "changes"), since)
	}
	return fmt.Sprintf("Drift: %s made in NetBox by hand (from %s by people since %s; controller account: %s).",
		plural(len(r.Findings), "change", "changes"),
		plural(r.Entries, "change log entry", "change log entries"), since, strings.Join(r.Controllers, ", "))
}

// settled says what needed no action, so that the count of entries read and
// the count of findings can be reconciled by the reader.
func (r *Report) settled() []string {
	var out []string
	add := func(n int, one, many string) {
		if n > 0 {
			out = append(out, plural(n, one, many))
		}
	}
	add(r.Recorded, "field already in the YAML", "fields already in the YAML")
	add(r.Reverted, "field changed and changed back", "fields changed and changed back")
	add(r.Overwritten, "field a sync has written since", "fields a sync has written since")
	add(r.Undeclared, "custom field the YAML does not declare", "custom fields the YAML does not declare")
	add(len(r.NotCarried), "field the YAML has no key for", "fields the YAML has no key for")
	add(r.Automation, "entry by other automation", "entries by other automation")
	add(r.Outside, "entry about users, tokens and the like", "entries about users, tokens and the like")
	return out
}

func (f Finding) what() string {
	switch {
	case f.edit != nil && f.edit.add != nil:
		return "new: " + show(f.New)
	case f.Field != "" && (f.Class == Changed || f.Class == Conflict):
		return fmt.Sprintf("%s: %s → %s", f.Field, show(f.Old), show(f.New))
	case f.Field != "":
		return f.Field
	}
	return ""
}

func (f Finding) by() string {
	if f.User == "" {
		return ""
	}
	return fmt.Sprintf("%s, %s", f.User, f.Time.UTC().Format("2006-01-02 15:04"))
}

// Text renders the report for a terminal or a job log.
func (r *Report) Text(written bool) string {
	var b strings.Builder
	b.WriteString(r.headline() + "\n")
	for _, s := range r.sections(written) {
		fmt.Fprintf(&b, "\n%s (%d)\n", s.title, len(s.findings))
		file := "\x00"
		for _, f := range s.findings {
			if f.File != file {
				file = f.File
				if file != "" {
					fmt.Fprintf(&b, "  %s\n", file)
				}
			}
			line := "    " + f.Label()
			if w := f.what(); w != "" {
				line += "  " + w
			}
			if by := f.by(); by != "" {
				line += "  (" + by + ")"
			}
			b.WriteString(line + "\n")
			for _, note := range []string{f.NotWritten, f.Note} {
				if note != "" {
					b.WriteString("      " + note + "\n")
				}
			}
		}
	}
	if settled := r.settled(); len(settled) > 0 {
		b.WriteString("\nNothing to do for: " + strings.Join(settled, ", ") + ".\n")
	}
	if len(r.NotCarried) > 0 {
		b.WriteString("Set in NetBox, no key in the YAML (a sync leaves them alone):\n")
		for _, n := range r.NotCarried {
			b.WriteString("  " + n + "\n")
		}
	}
	if len(r.Lost) > 0 {
		b.WriteString("Set by hand and replaced by a sync before it was recorded (put back in the YAML if it was right):\n")
		for _, n := range r.Lost {
			b.WriteString("  " + n + "\n")
		}
	}
	if r.Drift() && !r.BaseKnown {
		b.WriteString("\nThe commit NetBox was last synced to is not known here, so a field the YAML changed since could not be told from one it did not; review each change.\n")
	}
	return b.String()
}

// Markdown renders the report as the description of a merge request.
func (r *Report) Markdown(written bool) string {
	var b strings.Builder
	b.WriteString(r.headline() + "\n")
	for _, s := range r.sections(written) {
		fmt.Fprintf(&b, "\n### %s (%d)\n\n", s.title, len(s.findings))
		byFile := map[string][]Finding{}
		var files []string
		for _, f := range s.findings {
			if _, ok := byFile[f.File]; !ok {
				files = append(files, f.File)
			}
			byFile[f.File] = append(byFile[f.File], f)
		}
		sort.Strings(files)
		for _, file := range files {
			if file != "" {
				fmt.Fprintf(&b, "`%s`\n\n", file)
			}
			for _, f := range byFile[file] {
				line := "- **" + f.Label() + "**"
				if w := f.what(); w != "" {
					line += " — `" + strings.ReplaceAll(w, "`", "'") + "`"
				}
				if by := f.by(); by != "" {
					line += " (" + by + ")"
				}
				b.WriteString(line + "\n")
				for _, note := range []string{f.NotWritten, f.Note} {
					if note != "" {
						b.WriteString("  - " + note + "\n")
					}
				}
			}
			b.WriteString("\n")
		}
	}
	if settled := r.settled(); len(settled) > 0 {
		b.WriteString("\nNothing to do for: " + strings.Join(settled, ", ") + ".\n")
	}
	for _, list := range []struct {
		title string
		items []string
	}{
		{"Set in NetBox, no key in the YAML (a sync leaves them alone)", r.NotCarried},
		{"Set by hand and replaced by a sync before it was recorded (put back in the YAML if it was right)", r.Lost},
	} {
		if len(list.items) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n### %s (%d)\n\n", list.title, len(list.items))
		for _, n := range list.items {
			b.WriteString("- `" + strings.ReplaceAll(n, "`", "'") + "`\n")
		}
	}
	if r.Drift() && !r.BaseKnown {
		b.WriteString("\nThe commit NetBox was last synced to is not known here, so a field the YAML changed since could not be told from one it did not; review each change.\n")
	}
	return b.String()
}

// JSONFinding is a finding as --output json prints it.
type JSONFinding struct {
	Class      Class       `json:"class"`
	Kind       string      `json:"kind"`
	Object     string      `json:"object"`
	Entry      string      `json:"entry,omitempty"`
	Field      string      `json:"field,omitempty"`
	YAML       interface{} `json:"yaml"`
	NetBox     interface{} `json:"netbox"`
	User       string      `json:"user,omitempty"`
	Time       string      `json:"time,omitempty"`
	File       string      `json:"file,omitempty"`
	Line       int         `json:"line,omitempty"`
	Note       string      `json:"note,omitempty"`
	Written    bool        `json:"written"`
	NotWritten string      `json:"not_written,omitempty"`
	// AtStake says whether a full sync would undo what the finding is
	// about.
	AtStake bool `json:"at_stake"`
}

// JSONReport is the report as --output json prints it.
type JSONReport struct {
	Drift       bool          `json:"drift"`
	AtStake     bool          `json:"at_stake"`
	Controllers []string      `json:"controllers"`
	Entries     int           `json:"entries"`
	Findings    []JSONFinding `json:"findings"`
	Recorded    int           `json:"recorded"`
	Reverted    int           `json:"reverted"`
	Overwritten int           `json:"overwritten"`
	Lost        []string      `json:"lost"`
	Undeclared  int           `json:"undeclared_custom_fields"`
	NotCarried  []string      `json:"not_carried"`
	Automation  int           `json:"automation_entries"`
	Outside     int           `json:"outside_entries"`
	BaseKnown   bool          `json:"base_known"`
	Warnings    []string      `json:"warnings"`
}

// JSON returns the report in its machine-readable form.
func (r *Report) JSON() JSONReport {
	out := JSONReport{
		Drift: r.Drift(), AtStake: r.AtStake(), Controllers: r.Controllers, Entries: r.Entries,
		Findings: make([]JSONFinding, 0, len(r.Findings)),
		Recorded: r.Recorded, Reverted: r.Reverted, Overwritten: r.Overwritten,
		Lost:       append([]string{}, r.Lost...),
		Undeclared: r.Undeclared, NotCarried: append([]string{}, r.NotCarried...),
		Automation: r.Automation, Outside: r.Outside, BaseKnown: r.BaseKnown,
		Warnings: append([]string{}, r.Warnings...),
	}
	for _, f := range r.Findings {
		jf := JSONFinding{
			Class: f.Class, Kind: f.Kind, Object: f.Object, Entry: f.Entry, Field: f.Field,
			YAML: f.Old, NetBox: f.New, User: f.User, File: f.File, Line: f.Line,
			Note: f.Note, Written: f.Written, NotWritten: f.NotWritten, AtStake: f.AtStake(),
		}
		if !f.Time.IsZero() {
			jf.Time = f.Time.UTC().Format("2006-01-02T15:04:05Z")
		}
		out.Findings = append(out.Findings, jf)
	}
	return out
}
