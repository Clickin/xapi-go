package xapi

import (
	"encoding"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
)

type field struct {
	name, typ                           string
	index                               []int
	optional, rowtype, orgrow, constant bool
	constValue                          string
	hasConstValue                       bool
	size                                int
	plan                                valuePlan
}
type dataset struct {
	name         string
	index        []int
	elem         reflect.Type
	fields       []field
	columns      []field // fields that are not constants, in order
	constants    []field
	lookup       map[string]int
	tracked      bool
	rowTypeIndex []int
	orgRowIndex  []int
}
type schema struct {
	typ      reflect.Type
	params   []field
	datasets []dataset
}

var schemas sync.Map

func compileSchema(t reflect.Type) (*schema, error) {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil, &TypeError{Want: "struct", Got: t.String()}
	}
	if x, ok := schemas.Load(t); ok {
		return x.(*schema), nil
	}
	s := &schema{typ: t}
	seen := map[string]bool{}
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		if sf.PkgPath != "" {
			continue
		}
		tag := sf.Tag.Get("xapi")
		if tag == "" {
			continue
		}
		kv := parseTag(tag)
		if err := validateTag(kv, sf.Name); err != nil {
			return nil, err
		}
		if id := kv["param"]; id != "" {
			if seen[id] {
				return nil, dup(id)
			}
			seen[id] = true
			f := newField(sf, []int{i}, kv, id)
			if f.typ == "" {
				f.typ = inferType(sf.Type)
			}
			if err := validateFieldType(sf.Type, f.typ, sf.Name); err != nil {
				return nil, err
			}
			f.plan = compileValuePlan(sf.Type, f.typ, f.name)
			s.params = append(s.params, f)
		}
		if id := kv["dataset"]; id != "" {
			if seen[id] {
				return nil, dup(id)
			}
			seen[id] = true
			et := sf.Type
			tracked := false
			if et.Kind() == reflect.Slice {
				et = et.Elem()
			}
			if et.Kind() == reflect.Struct && et.NumField() == 3 && et.Field(0).Name == "Type" && et.Field(1).Name == "Current" {
				tracked = true
				et = et.Field(1).Type
			}
			if sf.Type.Kind() != reflect.Slice {
				return nil, &TypeError{Want: "slice dataset", Got: sf.Type.String()}
			}
			if et.Kind() != reflect.Struct {
				return nil, &TypeError{Want: "struct dataset row", Got: et.String()}
			}
			fs, err := fields(et)
			if err != nil {
				return nil, err
			}
			lookup := make(map[string]int, len(fs))
			for j := range fs {
				lookup[fs[j].name] = j
			}
			var rowTypeIndex, orgRowIndex []int
			for j := 0; j < et.NumField(); j++ {
				sf := et.Field(j)
				kv := parseTag(sf.Tag.Get("xapi"))
				if _, ok := kv["rowtype"]; ok {
					if rowTypeIndex != nil || sf.Type.Kind() != reflect.Uint8 {
						return nil, &TypeError{Want: "single uint8 rowtype field", Got: sf.Name}
					}
					rowTypeIndex = []int{j}
				}
				if _, ok := kv["orgrow"]; ok {
					if orgRowIndex != nil || sf.Type.Kind() != reflect.Pointer || sf.Type.Elem() != et {
						return nil, &TypeError{Want: "single pointer orgrow field", Got: sf.Name}
					}
					orgRowIndex = []int{j}
				}
			}
			var columns, constants []field
			for _, f := range fs {
				if f.constant {
					constants = append(constants, f)
				} else {
					columns = append(columns, f)
				}
			}
			s.datasets = append(s.datasets, dataset{name: id, index: []int{i}, elem: et, fields: fs, columns: columns, constants: constants, lookup: lookup, tracked: tracked, rowTypeIndex: rowTypeIndex, orgRowIndex: orgRowIndex})
		}
	}
	schemas.Store(t, s)
	return s, nil
}
func fields(t reflect.Type) ([]field, error) {
	var out []field
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		if sf.PkgPath != "" {
			continue
		}
		kv := parseTag(sf.Tag.Get("xapi"))
		if err := validateTag(kv, sf.Name); err != nil {
			return nil, err
		}
		id := kv["col"]
		constant := false
		if id == "" {
			id = kv["const"]
			constant = id != ""
		}
		if id == "" {
			continue
		}
		typ := normalizeWireType(kv["type"])
		if typ == "" {
			typ = inferType(sf.Type)
		}
		if typ == "" {
			return nil, &TypeError{Want: "explicit wire type", Got: sf.Name}
		}
		if err := validateFieldType(sf.Type, typ, sf.Name); err != nil {
			return nil, err
		}
		n := newField(sf, []int{i}, kv, id)
		n.constant = constant
		n.typ = typ
		n.plan = compileValuePlan(sf.Type, n.typ, n.name)
		if raw, ok := kv["size"]; ok {
			v, err := strconv.Atoi(raw)
			if err != nil || v <= 0 {
				return nil, &TypeError{Want: "positive column size", Got: raw}
			}
			n.size = v
		}
		for _, prior := range out {
			if prior.name == n.name {
				return nil, dup(n.name)
			}
		}
		out = append(out, n)
	}
	return out, nil
}

var validWireTypes = map[string]bool{
	"STRING": true, "SHORT": true, "INT": true, "LONG": true,
	"UINT": true, "ULONG": true, "FLOAT": true,
	"DOUBLE": true, "DECIMAL": true, "BIGDECIMAL": true,
	"DATE": true, "TIME": true, "DATETIME": true,
	"BLOB": true, "BOOLEAN": true,
}

func validateTag(kv map[string]string, fieldName string) error {
	roles := 0
	for _, key := range []string{"param", "dataset", "col", "const"} {
		if _, ok := kv[key]; ok {
			roles++
			if kv[key] == "" {
				return &TypeError{Want: "non-empty tag id", Got: fieldName}
			}
		}
	}
	if roles > 1 {
		return &TypeError{Want: "one xapi tag role", Got: fieldName}
	}
	if raw, ok := kv["type"]; ok && !validWireTypes[normalizeWireType(raw)] {
		return &TypeError{Want: "supported wire type", Got: raw}
	}
	return nil
}

var (
	textUnmarshalerType = reflect.TypeOf((*encoding.TextUnmarshaler)(nil)).Elem()
	blobSourceType      = reflect.TypeOf((*BlobSource)(nil)).Elem()
)

func validateFieldType(t reflect.Type, typ, fieldName string) error {
	if !validWireTypes[typ] {
		return &TypeError{Want: "supported wire type", Got: typ}
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
		if t.Kind() == reflect.Pointer {
			return &TypeError{Want: "non-nested pointer field", Got: fieldName}
		}
	}
	if isOptionalType(t) {
		v, _ := t.FieldByName("Value")
		t = v.Type
		for t.Kind() == reflect.Pointer {
			return &TypeError{Want: "non-nested pointer field", Got: fieldName}
		}
	}
	if typ == "BLOB" {
		if (t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8) || t.Implements(blobSourceType) || reflect.PointerTo(t).Implements(blobSourceType) {
			return nil
		}
		return &TypeError{Want: "[]byte or BlobSource", Got: fieldName}
	}
	if t.Kind() == reflect.Struct && !reflect.PointerTo(t).Implements(textUnmarshalerType) {
		return &TypeError{Want: "scalar field", Got: fieldName}
	}
	return nil
}

func isOptionalType(t reflect.Type) bool {
	return optionalLayoutOf(t).ok
}

// optionalLayout is where an Optional-shaped struct keeps its fields: a
// struct of three fields with bool Present and Null and a Value.
type optionalLayout struct {
	ok                   bool
	present, null, value []int
}

var optionalLayouts sync.Map // reflect.Type -> optionalLayout

// optionalLayoutOf looks the fields up by name once per type; encoding asks
// for every cell.
func optionalLayoutOf(t reflect.Type) optionalLayout {
	if t.Kind() != reflect.Struct || t.NumField() != 3 {
		return optionalLayout{}
	}
	if l, ok := optionalLayouts.Load(t); ok {
		return l.(optionalLayout)
	}
	var l optionalLayout
	p, pok := t.FieldByName("Present")
	n, nok := t.FieldByName("Null")
	v, vok := t.FieldByName("Value")
	if pok && nok && vok && p.Type.Kind() == reflect.Bool && n.Type.Kind() == reflect.Bool {
		l = optionalLayout{ok: true, present: p.Index, null: n.Index, value: v.Index}
	}
	optionalLayouts.Store(t, l)
	return l
}
func newField(sf reflect.StructField, idx []int, kv map[string]string, id string) field {
	value, hasValue := kv["value"]
	return field{name: id, typ: normalizeWireType(kv["type"]), index: idx, optional: kv["optional"] != "", rowtype: kv["rowtype"] != "", orgrow: kv["orgrow"] != "", constValue: value, hasConstValue: hasValue}
}

var wireTypeSeparators = strings.NewReplacer("-", "_", " ", "_")

func normalizeWireType(s string) string {
	normalized := wireTypeSeparators.Replace(strings.ToUpper(strings.TrimSpace(s)))
	switch normalized {
	case "BIG_DECIMAL":
		return "BIGDECIMAL"
	case "DATE_TIME":
		return "DATETIME"
	case "BOOL":
		return "BOOLEAN"
	default:
		return normalized
	}
}
func parseTag(s string) map[string]string {
	m := map[string]string{}
	for _, x := range strings.Split(s, ",") {
		// Spaces after value= are part of the constant, including trailing ones.
		if value, ok := strings.CutPrefix(strings.TrimLeft(x, " \t"), "value="); ok {
			m["value"] = value
			continue
		}
		p := strings.SplitN(strings.TrimSpace(x), "=", 2)
		if len(p) == 2 {
			m[p[0]] = p[1]
		} else if len(p) == 1 && p[0] != "" {
			m[p[0]] = p[0]
		}
	}
	return m
}
func inferType(t reflect.Type) string {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Name() {
	case "Decimal", "Date", "Time", "DateTime":
		return ""
	}
	switch t.Kind() {
	case reflect.String:
		return "STRING"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return "LONG"
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "LONG"
	case reflect.Float32:
		return "FLOAT"
	case reflect.Float64:
		return "DOUBLE"
	case reflect.Bool:
		return "BOOLEAN"
	case reflect.Slice:
		// BLOB is deliberately explicit so a byte slice cannot silently use
		// the wrong wire representation.
	}
	return ""
}
func dup(s string) error { return &TypeError{Want: "unique tag id", Got: s} }

func validateWireColumns(d *dataset, wire map[string]string, o options) error {
	for id, typ := range wire {
		if err := validateWireColumn(d, id, typ, o); err != nil {
			return err
		}
	}
	return nil
}

func validateWireColumn(d *dataset, id, typ string, o options) error {
	i, known := d.lookup[id]
	if !known {
		if o.unknown == ErrorUnknownColumns {
			return fmt.Errorf("xapi: unknown ColumnInfo column %s.%s", d.name, id)
		}
		return nil
	}
	if o.strict && typ != "" && normalizeWireType(typ) != d.fields[i].typ {
		return fmt.Errorf("xapi: %s.%s wire type %s does not match DTO type %s", d.name, id, typ, d.fields[i].typ)
	}
	return nil
}
