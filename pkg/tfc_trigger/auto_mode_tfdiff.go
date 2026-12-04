package tfc_trigger

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// tfChangeKind is how a Terraform file differs between an MR's base and its
// head.
type tfChangeKind string

const (
	// tfAttributeChanged is an attribute, or a key of an object value, whose
	// value changed. It is the only kind a class's allowedChanges can allow.
	tfAttributeChanged tfChangeKind = "changes"
	tfAttributeAdded   tfChangeKind = "adds"
	tfAttributeRemoved tfChangeKind = "removes"
	tfBlockAdded       tfChangeKind = "adds the block"
	tfBlockRemoved     tfChangeKind = "removes the block"
	tfFileAdded        tfChangeKind = "adds the file"
	tfFileDeleted      tfChangeKind = "deletes the file"
	tfFileRenamed      tfChangeKind = "renames the file"
	tfFileUnreadable   tfChangeKind = "cannot be read"
	tfFileUnparsable   tfChangeKind = "cannot be parsed"
	tfFileUnsupported  tfChangeKind = "cannot be compared"
)

// tfChange is one difference in a Terraform file. Address is empty for a
// change to the whole file.
type tfChange struct {
	File    string
	Kind    tfChangeKind
	Address string
	Detail  string
}

// describe completes "it ...", for the reason an MR fits no class.
func (c tfChange) describe() string {
	switch {
	case c.Address != "":
		return fmt.Sprintf("%s `%s` in `%s`", c.Kind, c.Address, c.File)
	case c.Detail != "":
		return fmt.Sprintf("changes `%s`, which %s (%s)", c.File, c.Kind, c.Detail)
	case c.Kind == tfFileUnreadable || c.Kind == tfFileUnparsable || c.Kind == tfFileUnsupported:
		return fmt.Sprintf("changes `%s`, which %s", c.File, c.Kind)
	}
	return fmt.Sprintf("%s `%s`", c.Kind, c.File)
}

// isTerraformFile reports whether file is Terraform configuration: HCL
// (`.tf`) or JSON (`.tf.json`). Other files, such as lock files and variable
// files, are not compared.
func isTerraformFile(file string) bool {
	lower := strings.ToLower(file)
	return strings.HasSuffix(lower, ".tf") || strings.HasSuffix(lower, ".tf.json")
}

// diffTerraformFile compares the base and head versions of a `.tf` file, block
// by block and attribute by attribute, and returns how they differ, blocks
// first, each sorted by address. Expressions are compared token by token, so
// whitespace, line breaks and comments are not changes.
//
// An address is the block type and its labels, then each nested block's type
// and labels, then the attribute name and, for an object value with static
// keys, its keys, all joined by dots: `module.vpc.version`, or
// `terraform.required_providers.aws.version` for the version of the aws entry
// of required_providers. Blocks that share an address in one body, such as
// repeated ingress blocks, get an index: `ingress[0]`.
func diffTerraformFile(file string, base, head []byte) []tfChange {
	if strings.HasSuffix(strings.ToLower(file), ".tf.json") {
		return []tfChange{{File: file, Kind: tfFileUnsupported, Detail: "JSON configuration is not compared"}}
	}
	baseEntries, err := parseTerraformEntries(file, base)
	if err != nil {
		return []tfChange{{File: file, Kind: tfFileUnparsable, Detail: "at the MR's base: " + err.Error()}}
	}
	headEntries, err := parseTerraformEntries(file, head)
	if err != nil {
		return []tfChange{{File: file, Kind: tfFileUnparsable, Detail: "at the MR's head: " + err.Error()}}
	}

	var blocks, attrs []tfChange
	for addr := range baseEntries.blocks {
		if !headEntries.blocks[addr] {
			blocks = append(blocks, tfChange{File: file, Kind: tfBlockRemoved, Address: addr})
		}
	}
	for addr := range headEntries.blocks {
		if !baseEntries.blocks[addr] {
			blocks = append(blocks, tfChange{File: file, Kind: tfBlockAdded, Address: addr})
		}
	}
	// An attribute of a block that was added or removed is that block's
	// change, not one of its own.
	inChangedBlock := func(addr string) bool {
		return slices.ContainsFunc(blocks, func(b tfChange) bool { return strings.HasPrefix(addr, b.Address+".") })
	}
	for addr, value := range baseEntries.attrs {
		headValue, ok := headEntries.attrs[addr]
		switch {
		case inChangedBlock(addr):
		case !ok:
			attrs = append(attrs, tfChange{File: file, Kind: tfAttributeRemoved, Address: addr})
		case headValue != value:
			attrs = append(attrs, tfChange{File: file, Kind: tfAttributeChanged, Address: addr})
		}
	}
	for addr := range headEntries.attrs {
		if _, ok := baseEntries.attrs[addr]; !ok && !inChangedBlock(addr) {
			attrs = append(attrs, tfChange{File: file, Kind: tfAttributeAdded, Address: addr})
		}
	}
	byAddress := func(a, b tfChange) int { return strings.Compare(a.Address, b.Address) }
	slices.SortFunc(blocks, byAddress)
	slices.SortFunc(attrs, byAddress)
	return append(blocks, attrs...)
}

// tfEntries are the block addresses of a Terraform file, and the normalized
// value of each attribute address.
type tfEntries struct {
	blocks map[string]bool
	attrs  map[string]string
}

// claim records that addr is taken, and fails when it already is. A label or
// key that contains a dot can spell an address another block or value has,
// such as `resource "x" "a.b"` and a block `b` in `resource "x" "a"`; one
// would hide the other's changes, so such a file is not compared at all.
func (e *tfEntries) claim(addr string) error {
	if _, dup := e.attrs[addr]; dup || e.blocks[addr] {
		return fmt.Errorf("two blocks or values have the address %s", addr)
	}
	return nil
}

func parseTerraformEntries(file string, src []byte) (*tfEntries, error) {
	f, diags := hclsyntax.ParseConfig(src, file, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, diags
	}
	body, ok := f.Body.(*hclsyntax.Body)
	if !ok {
		return nil, fmt.Errorf("unexpected body type %T", f.Body)
	}
	e := &tfEntries{blocks: map[string]bool{}, attrs: map[string]string{}}
	if err := e.addBody(src, file, body, ""); err != nil {
		return nil, err
	}
	return e, nil
}

func joinAddress(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}

func (e *tfEntries) addBody(src []byte, file string, body *hclsyntax.Body, prefix string) error {
	for name, attr := range body.Attributes {
		if err := e.addExpr(src, file, attr.Expr, joinAddress(prefix, name)); err != nil {
			return err
		}
	}
	keyOf := func(b *hclsyntax.Block) string {
		return joinAddress(prefix, strings.Join(append([]string{b.Type}, b.Labels...), "."))
	}
	count := map[string]int{}
	for _, b := range body.Blocks {
		count[keyOf(b)]++
	}
	index := map[string]int{}
	for _, b := range body.Blocks {
		addr := keyOf(b)
		if count[addr] > 1 {
			i := index[addr]
			index[addr]++
			addr = fmt.Sprintf("%s[%d]", addr, i)
		}
		if err := e.claim(addr); err != nil {
			return err
		}
		e.blocks[addr] = true
		if err := e.addBody(src, file, b.Body, addr); err != nil {
			return err
		}
	}
	return nil
}

// addExpr records expr at addr. An object value whose keys are all static
// names, each used once, is recorded key by key, so that a change to one key
// has its own address.
func (e *tfEntries) addExpr(src []byte, file string, expr hclsyntax.Expression, addr string) error {
	if obj, ok := expr.(*hclsyntax.ObjectConsExpr); ok && len(obj.Items) > 0 {
		keys := make([]string, 0, len(obj.Items))
		for _, item := range obj.Items {
			key := staticObjectKey(item.KeyExpr)
			if key == "" || slices.Contains(keys, key) {
				keys = nil
				break
			}
			keys = append(keys, key)
		}
		if keys != nil {
			for i, item := range obj.Items {
				if err := e.addExpr(src, file, item.ValueExpr, joinAddress(addr, keys[i])); err != nil {
					return err
				}
			}
			return nil
		}
	}
	value, err := normalizedExpr(src, file, expr)
	if err != nil {
		return err
	}
	if err := e.claim(addr); err != nil {
		return err
	}
	e.attrs[addr] = value
	return nil
}

// staticObjectKey returns the name an object key spells, as a bare word or a
// plain string, or "" when it is computed or would not be one address
// segment: a key with a dot or bracket, such as "kubernetes.io/name", makes
// the object compared as a whole.
func staticObjectKey(expr hclsyntax.Expression) string {
	key := staticObjectKeyName(expr)
	if strings.ContainsAny(key, ".[]") {
		return ""
	}
	return key
}

func staticObjectKeyName(expr hclsyntax.Expression) string {
	if k, ok := expr.(*hclsyntax.ObjectConsKeyExpr); ok {
		if name := hcl.ExprAsKeyword(k.Wrapped); name != "" {
			return name
		}
		expr = k.Wrapped
	}
	tmpl, ok := expr.(*hclsyntax.TemplateExpr)
	if !ok || len(tmpl.Parts) != 1 {
		return ""
	}
	lit, ok := tmpl.Parts[0].(*hclsyntax.LiteralValueExpr)
	if !ok || lit.Val.Type() != cty.String || !lit.Val.IsKnown() || lit.Val.IsNull() {
		return ""
	}
	return lit.Val.AsString()
}

// normalizedExpr returns expr's tokens without whitespace, line breaks and
// comments, so that only a change to the expression itself changes it.
func normalizedExpr(src []byte, file string, expr hclsyntax.Expression) (string, error) {
	rng := expr.Range()
	if rng.Start.Byte < 0 || rng.End.Byte > len(src) || rng.Start.Byte > rng.End.Byte {
		return "", fmt.Errorf("expression range %s is outside the file", rng)
	}
	tokens, diags := hclsyntax.LexExpression(src[rng.Start.Byte:rng.End.Byte], file, rng.Start)
	if diags.HasErrors() {
		return "", diags
	}
	var b strings.Builder
	for _, tok := range tokens {
		switch tok.Type {
		case hclsyntax.TokenComment, hclsyntax.TokenNewline, hclsyntax.TokenEOF:
			continue
		}
		b.Write(tok.Bytes)
		b.WriteByte(0)
	}
	return b.String(), nil
}

// matchAddress reports whether addr matches pattern: both split at dots into
// the same number of segments, and each segment of addr matches the pattern's
// with path.Match, so `*` stands for one segment or part of one.
func matchAddress(pattern, addr string) bool {
	p, a := strings.Split(pattern, "."), strings.Split(addr, ".")
	if len(p) != len(a) {
		return false
	}
	for i := range p {
		if ok, err := path.Match(p[i], a[i]); err != nil || !ok {
			return false
		}
	}
	return true
}

// validAddressPattern reports why pattern is not a valid allowedChanges
// pattern, or "".
func validAddressPattern(pattern string) string {
	if strings.TrimSpace(pattern) == "" {
		return "is empty"
	}
	for _, seg := range strings.Split(pattern, ".") {
		if seg == "" {
			return "has an empty segment"
		}
		if _, err := path.Match(seg, ""); err != nil {
			return fmt.Sprintf("has an invalid segment %q", seg)
		}
	}
	return ""
}

// changeAllowed reports whether patterns, a class's allowedChanges, allow c.
// Only a changed value of an attribute present at both base and head can be
// allowed: an added or removed attribute or block, and any change to a whole
// file, never is.
func changeAllowed(c tfChange, patterns []string) bool {
	return c.Kind == tfAttributeChanged && slices.ContainsFunc(patterns, func(p string) bool { return matchAddress(p, c.Address) })
}
