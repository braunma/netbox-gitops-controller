// SPDX-License-Identifier: Apache-2.0

package export

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/braunma/netbox-gitops-controller/pkg/loader"
)

// Where an export puts what it writes.
//
// The files are laid out the way a hand-written repository is, so that an
// export adds to it instead of standing next to it: a shared definition goes
// into the file that already holds that kind, a site's racks, VLANs and
// prefixes into that site's file, and the inventory into one file per site
// and device type, with what the devices share in `defaults`.

// pendingFile is a file of the export while objects are still added to it.
type pendingFile struct {
	path, kind string
	entries    []*yaml.Node
}

// homeKey names the files that already declare a kind, per site for the
// kinds that are kept per site.
func homeKey(kind, site string) string { return kind + "\x00" + site }

// noteHome records the file a declared object lives in, relative to the data
// directory. Without a data directory (or for an object from outside it, such
// as a library root) there is nothing to record.
func (d *declaredIndex) noteHome(ds *loader.Dataset, dataDir, kind, site string, obj any) {
	if dataDir == "" {
		return
	}
	rel := relOrigin(ds, dataDir, obj)
	if rel == "" || d.skip[rel] || d.parked(rel) {
		return
	}
	key := homeKey(kind, site)
	if d.homes[key] == nil {
		d.homes[key] = map[string]bool{}
	}
	d.homes[key][rel] = true
}

// parked reports whether a file matches one of the loader's ignore patterns
// (by its base name, as the loader matches them). The sync does not read such
// a file, so an object put there would stop being applied, or never start.
func (d declaredIndex) parked(rel string) bool {
	return matchesAny(d.ignore, rel)
}

func matchesAny(patterns []string, rel string) bool {
	base := path.Base(filepath.ToSlash(rel))
	for _, pattern := range patterns {
		if ok, err := path.Match(pattern, base); err == nil && ok {
			return true
		}
	}
	return false
}

// relOrigin returns the file that declares obj, relative to the data
// directory and with forward slashes; "" for an object from outside it.
func relOrigin(ds *loader.Dataset, dataDir string, obj any) string {
	origin, ok := ds.Origins[obj]
	if !ok || origin.File == "" {
		return ""
	}
	root, err := filepath.Abs(dataDir)
	if err != nil {
		return ""
	}
	file, err := filepath.Abs(origin.File)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(root, file)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(rel)
}

// deviceTypesRoot is where device types live.
const deviceTypesRoot = "definitions/device_types"

// noteTypeDirs records, per device role, the folders the repository keeps
// the device types of that role's devices in (servers/, switches/, ...).
func (d *declaredIndex) noteTypeDirs(ds *loader.Dataset, dataDir string) {
	dirOf := map[string]string{}
	for _, dt := range ds.DeviceTypes {
		rel := relOrigin(ds, dataDir, dt)
		if rel == "" || d.skip[rel] || d.parked(rel) || !strings.HasPrefix(rel, deviceTypesRoot+"/") {
			continue
		}
		dirOf[dt.Slug] = path.Dir(rel)
	}
	for _, dev := range ds.Devices {
		if rel := relOrigin(ds, dataDir, dev); rel == "" || d.skip[rel] || d.parked(rel) {
			continue
		}
		dir, ok := dirOf[dev.DeviceTypeSlug]
		if !ok || dev.RoleSlug == "" {
			continue
		}
		if d.typeDirs[dev.RoleSlug] == nil {
			d.typeDirs[dev.RoleSlug] = map[string]bool{}
		}
		d.typeDirs[dev.RoleSlug][dir] = true
	}
}

// deviceTypeDir is the folder a device type goes into: the one the repository
// keeps the types of devices with these roles in, when that is one folder;
// else the root of the device types, from where it can be moved.
func (d declaredIndex) deviceTypeDir(roles map[string]bool) string {
	dirs := map[string]bool{}
	for role := range roles {
		for dir := range d.typeDirs[role] {
			dirs[dir] = true
		}
	}
	if len(dirs) == 1 {
		for dir := range dirs {
			return dir
		}
	}
	return deviceTypesRoot
}

// home returns the one file that declares every object of a kind (at a site)
// so far, or "" when there is none or the kind is spread over several: then
// no file is the obvious place, and the export names its own.
func (d declaredIndex) home(kind, site string) string {
	files := d.homes[homeKey(kind, site)]
	if len(files) != 1 {
		return ""
	}
	for f := range files {
		return f
	}
	return ""
}

// defsFile is the file a kind's definitions go into: the one that holds the
// kind already, else one named after the site (for the kinds kept per site)
// or after the folder.
func (e *exporter) defsFile(kind, folder, site string) string {
	if h := e.declared.home(kind, site); h != "" {
		return h
	}
	name := path.Base(folder)
	switch {
	case site != "":
		name = fileName(site)
	case folder == "extras":
		name = "tags"
	}
	return path.Join("definitions", folder, name+".yaml")
}

// addBySite adds a kind that is kept in one file per site, each object to
// its site's file.
func addBySite[T any](e *exporter, kind, folder string, items []T, site func(T) string) {
	for _, item := range items {
		e.addFile(e.defsFile(kind, folder, site(item)), kind, item)
	}
}

// addFile adds objects (one, or a slice of them) to a file of the export.
// Objects added to one path end up in one file.
func (e *exporter) addFile(p, kind string, objects interface{}) {
	var node yaml.Node
	if err := node.Encode(objects); err != nil {
		// The models are plain structs; marshalling them cannot fail short
		// of a programming error, and dropping a file silently would be worse.
		panic(fmt.Sprintf("export: rendering %s: %v", p, err))
	}
	shortKeys(&node)
	entries := []*yaml.Node{&node}
	if node.Kind == yaml.SequenceNode {
		entries = node.Content
	}
	e.addNodes(p, kind, entries)
}

// addNodes adds objects, as the mappings they are written as, to a file.
func (e *exporter) addNodes(p, kind string, entries []*yaml.Node) {
	if len(entries) == 0 {
		return
	}
	for _, n := range entries {
		if e.opts.Note != "" {
			n.HeadComment = strings.TrimPrefix(n.HeadComment+"\n"+e.opts.Note, "\n")
		}
	}
	// Two kinds never share a file: the loader reads a folder as one kind.
	ext := path.Ext(p)
	stem := strings.TrimSuffix(p, ext)
	for n := 2; ; n++ {
		f, taken := e.files[p]
		if !taken {
			e.files[p] = &pendingFile{path: p, kind: kind}
			e.fileOrder = append(e.fileOrder, p)
			break
		}
		if f.kind == kind {
			break
		}
		p = fmt.Sprintf("%s-%d%s", stem, n, ext)
	}
	e.files[p].entries = append(e.files[p].entries, entries...)
	e.res.Exported[kind] += len(entries)
	if e.opts.Keep {
		if e.res.Objects == nil {
			e.res.Objects = map[string][]map[string]interface{}{}
		}
		for _, entry := range entries {
			var m map[string]interface{}
			if err := entry.Decode(&m); err == nil {
				e.res.Objects[kind] = append(e.res.Objects[kind], m)
			}
		}
	}
}

// finish renders the files that were added.
func (e *exporter) finish() {
	for _, p := range e.fileOrder {
		f := e.files[p]
		header := fileHeader
		switch {
		case e.header != "":
			header = e.header
		case e.opts.All:
			header = referenceFileHeader
		}
		data, err := render(layout(f.kind, f.entries), header)
		if err != nil {
			panic(fmt.Sprintf("export: rendering %s: %v", p, err))
		}
		e.res.Files = append(e.res.Files, File{
			Path: p, Kind: f.kind, Objects: len(f.entries), Data: data, entries: f.entries, note: e.note,
		})
	}
}

// shared lists, per kind, the fields a file's `defaults` may take over when
// every object of the file has the same value: the ones a hand-written file
// states once. Only fields the loader hands an object unchanged when it has
// none of its own are listed — not `tags` (merged) or `interfaces` (keyed by
// name in defaults).
var shared = map[string][]string{
	kindRack:      {"site", "u_height", "width", "tenant", "status"},
	kindVLANGroup: {"site"},
	kindVLAN:      {"site", "group", "tenant", "status"},
	kindPrefix:    {"site", "vrf", "tenant", "status"},
	kindDevice:    {"site", "device_type", "role", "rack", "tenant", "status", "face", "modules", "power"},
	kindVM:        {"cluster", "site", "tenant", "role", "status"},
}

// listKey is the key a grouped file lists its objects under.
func listKey(kind string) string {
	if kind == kindDevice {
		return "devices"
	}
	return "items"
}

// layout builds the document of a file: a plain list, or — when its objects
// share fields — the grouped form with those fields in `defaults`.
func layout(kind string, entries []*yaml.Node) *yaml.Node {
	list := &yaml.Node{Kind: yaml.SequenceNode}
	defaults := &yaml.Node{Kind: yaml.MappingNode}
	var common []string
	if len(entries) > 1 {
		for _, key := range shared[kind] {
			first := mapValue(entries[0], key)
			same := first != nil
			for _, entry := range entries[1:] {
				same = same && sameNode(first, mapValue(entry, key))
			}
			if same {
				common = append(common, key)
				// The key comes along with the comment above it.
				defaults.Content = append(defaults.Content, cloneNode(mapKey(entries[0], key)), cloneNode(first))
			}
		}
	}
	if len(common) == 0 {
		list.Content = entries
		return list
	}
	for _, entry := range entries {
		c := cloneNode(entry)
		for _, key := range common {
			dropKey(c, key)
		}
		list.Content = append(list.Content, c)
	}
	return &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
		scalar("defaults"), defaults, scalar(listKey(kind)), list,
	}}
}

func scalar(v string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}
}

func cloneNode(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	c := *n
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, child := range n.Content {
		c.Content[i] = cloneNode(child)
	}
	return &c
}

func mapValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func mapKey(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i]
		}
	}
	return scalar(key)
}

// sameNode reports whether two nodes hold the same value, whatever their
// style and comments.
func sameNode(a, b *yaml.Node) bool {
	if a == nil || b == nil {
		return false
	}
	if a.Kind != b.Kind || a.Tag != b.Tag || a.Value != b.Value || len(a.Content) != len(b.Content) {
		return false
	}
	for i := range a.Content {
		if !sameNode(a.Content[i], b.Content[i]) {
			return false
		}
	}
	return true
}

func dropKey(m *yaml.Node, key string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
			return
		}
	}
}

// encode writes a node as YAML with a two-space indent, and a blank line
// between the objects of its list so a long file can be read.
func encode(root *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	// The objects are the list items at the top level, or two columns in
	// under the list key of the grouped form. Nothing inside an object is
	// that far left, so the prefix cannot match a line of a block scalar.
	item := "- "
	if root.Kind == yaml.MappingNode {
		item = "  - "
	}
	var out []string
	seen := false
	for _, line := range strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n") {
		isItem := strings.HasPrefix(line, item)
		isList := root.Kind == yaml.MappingNode && !strings.HasPrefix(line, " ") && line != "defaults:"
		if (isItem && seen) || isList {
			// The blank line goes above the comment that heads the object,
			// not between the two: such a comment is written at the
			// object's own indentation, where nothing of an object is.
			at := len(out)
			if isItem {
				pad := item[:len(item)-2] + "#"
				for at > 0 && strings.HasPrefix(out[at-1], pad) {
					at--
				}
			}
			out = append(out[:at], append([]string{""}, out[at:]...)...)
		}
		seen = seen || isItem
		out = append(out, line)
	}
	return []byte(strings.Join(out, "\n") + "\n"), nil
}

// mergeNote heads the objects an export adds to a file that exists.
const mergeNote = "# Added by \"netbox-gitops export\": these exist in NetBox already, and the next sync adopts them."

// MergeInto returns existing — a file of the repository — with this file's
// objects added at the end of its list. Nothing that is there is rewritten:
// the lines are added to the text, so comments and layout stay.
//
// It refuses, with the reason, where adding would change what an object
// means or what the file declares: a file of one object, a list written in
// flow style, and `defaults` an exported object does not agree with. A field
// the object has with the same value as the file's defaults is left out of
// it; one it has differently stays and overrides the default.
func (f File) MergeInto(existing []byte) ([]byte, error) {
	if len(f.entries) == 0 {
		return nil, errors.New("this export cannot be added to a file")
	}
	mergeNote := mergeNote
	if f.note != "" {
		mergeNote = f.note
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(existing, &doc); err != nil {
		return nil, errors.New("it is not valid YAML")
	}
	text := strings.TrimRight(string(existing), "\n")
	entries := make([]*yaml.Node, len(f.entries))
	for i, entry := range f.entries {
		entries[i] = cloneNode(entry)
	}

	// A file of nothing but comments (a schema line, a note) gets the list.
	if len(doc.Content) == 0 {
		block, err := encode(&yaml.Node{Kind: yaml.SequenceNode, Content: entries})
		if err != nil {
			return nil, err
		}
		if text != "" {
			text += "\n"
		}
		return []byte(text + mergeNote + "\n" + string(block)), nil
	}

	root := doc.Content[0]
	before, defaults, err := loader.ItemNodes("it", root)
	if err != nil {
		return nil, errors.New(strings.TrimPrefix(err.Error(), "it: "))
	}
	lines := strings.Split(text, "\n")
	end := len(lines)
	var list *yaml.Node
	switch root.Kind {
	case yaml.SequenceNode:
		list = root
	case yaml.MappingNode:
		for i := 0; i+1 < len(root.Content); i += 2 {
			key := root.Content[i].Value
			if (key == "items" || key == "devices") && root.Content[i+1].Kind == yaml.SequenceNode {
				list = root.Content[i+1]
				if i+2 < len(root.Content) {
					// Whatever heads the next key belongs to that key.
					end = root.Content[i+2].Line - 1
					for end > 0 && strings.HasPrefix(strings.TrimSpace(lines[end-1]), "#") {
						end--
					}
				}
			}
		}
	}
	switch {
	case list == nil:
		return nil, errors.New("it declares a single object, not a list")
	case list.Style&yaml.FlowStyle != 0 || len(list.Content) == 0:
		return nil, errors.New("its list is written in flow style ([...]), which cannot take a line")
	}
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	first := lines[list.Content[0].Line-1]
	pad := first[:len(first)-len(strings.TrimLeft(first, " "))]
	if !strings.HasPrefix(strings.TrimLeft(first, " "), "-") {
		return nil, errors.New("its list does not have one entry per line")
	}

	if defaults != nil {
		if err := underDefaults(defaults, entries); err != nil {
			return nil, err
		}
	}

	block, err := encode(&yaml.Node{Kind: yaml.SequenceNode, Content: entries})
	if err != nil {
		return nil, err
	}
	insert := []string{"", pad + mergeNote}
	for _, line := range strings.Split(strings.TrimSuffix(string(block), "\n"), "\n") {
		if line != "" {
			line = pad + line
		}
		insert = append(insert, line)
	}
	out := append(append(append([]string{}, lines[:end]...), insert...), lines[end:]...)
	merged := []byte(strings.Join(out, "\n") + "\n")

	// The file must be what it was plus the objects; anything else is a
	// layout this cannot add to, and the file is left alone.
	var check yaml.Node
	if err := yaml.Unmarshal(merged, &check); err != nil || len(check.Content) == 0 {
		return nil, errors.New("its layout does not take the entries")
	}
	after, _, err := loader.ItemNodes("it", check.Content[0])
	if err != nil || len(after) != len(before)+len(entries) {
		return nil, errors.New("its layout does not take the entries")
	}
	return merged, nil
}

// underDefaults makes exported objects fit under a file's `defaults`: a field
// they have with the default's value is dropped, one they have differently
// stays. It fails for a default an object would pick up without having it —
// a missing field, or a list or block, which the loader merges into the
// object's own — because the sync would then write that value to NetBox.
func underDefaults(defaults *yaml.Node, entries []*yaml.Node) error {
	if defaults.Kind != yaml.MappingNode {
		return errors.New("its defaults are not a mapping of fields")
	}
	for i := 0; i+1 < len(defaults.Content); i += 2 {
		key, value := defaults.Content[i].Value, defaults.Content[i+1]
		if short, ok := shortNames[key]; ok {
			key = short
		}
		for _, entry := range entries {
			own := mapValue(entry, key)
			switch {
			case sameNode(own, value):
				dropKey(entry, key)
			case value.Kind != yaml.ScalarNode:
				// A list or block is merged with the object's own (tags,
				// power, interfaces), so only the very same one is safe.
				return fmt.Errorf("its defaults set %s for every entry, which %s does not have that way", key, entryName(entry))
			case own == nil:
				return fmt.Errorf("its defaults set %s: %s, which %s does not have", key, value.Value, entryName(entry))
			case own.Kind == yaml.ScalarNode && own.Value == value.Value:
				dropKey(entry, key)
			}
		}
	}
	return nil
}

// entryName names an object in a message: by its name, slug, model or prefix.
func entryName(entry *yaml.Node) string {
	for _, key := range []string{"name", "slug", "model", "prefix", "address"} {
		if v := mapValue(entry, key); v != nil && v.Value != "" {
			return v.Value
		}
	}
	return "an exported object"
}

// Canonical returns a model (a *models.DeviceConfig, a *models.VLAN, ...) as
// the mapping its YAML entry decodes to, with the short key names an export
// writes (site, role, rack). An exported object and a loaded one compared in
// this form differ only where their values do.
func Canonical(model interface{}) (map[string]interface{}, error) {
	var node yaml.Node
	if err := node.Encode(model); err != nil {
		return nil, err
	}
	shortKeys(&node)
	var m map[string]interface{}
	if err := node.Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
}

// ShortKey returns the short form of a model key (site_slug -> site), or the
// key itself when it has none, and LongKey the reverse.
func ShortKey(key string) string {
	if short, ok := shortNames[key]; ok {
		return short
	}
	return key
}

// LongKeys returns the canonical keys a short key may stand for.
func LongKeys(short string) []string {
	var out []string
	for long, s := range shortNames {
		if s == short {
			out = append(out, long)
		}
	}
	sort.Strings(out)
	return out
}
