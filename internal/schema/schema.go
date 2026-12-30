package schema

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"text/scanner"

	"github.com/graph-gophers/graphql-go/ast"
	"github.com/graph-gophers/graphql-go/errors"
	"github.com/graph-gophers/graphql-go/internal/common"
)

// New initializes an instance of Schema.
func New() *ast.Schema {
	s := &ast.Schema{
		SchemaDefinition: ast.SchemaDefinition{
			EntryPointNames: make(map[string]string),
		},
		Types:      make(map[string]ast.NamedType),
		Directives: make(map[string]*ast.DirectiveDefinition),
	}
	m := newMeta()
	maps.Copy(s.Types, m.Types)
	maps.Copy(s.Directives, m.Directives)
	return s
}

func Parse(s *ast.Schema, schemaString string, useStringDescriptions bool) error {
	l := common.NewLexer(schemaString, useStringDescriptions)
	err := l.CatchSyntaxError(func() { parseSchema(s, l) })
	if err != nil {
		return err
	}

	for _, enum := range s.Enums {
		if err := validateEnumValues(enum); err != nil {
			return err
		}
	}

	if err := mergeExtensions(s); err != nil {
		return err
	}
	if err := resolveDirectives(s, s.SchemaDefinition.Directives, "SCHEMA"); err != nil {
		return err
	}

	for _, t := range s.Types {
		if err := resolveNamedType(s, t); err != nil {
			return err
		}
	}
	if err := validateInputObjectCycles(s); err != nil {
		return err
	}
	for _, d := range s.Directives {
		for _, arg := range d.Arguments {
			t, err := common.ResolveType(arg.Type, s.Resolve)
			if err != nil {
				return err
			}
			if err := validateInputType(t); err != nil {
				return errors.Errorf("directive %q argument %q: %s", d.Name, arg.Name.Name, err)
			}
			arg.Type = t
		}
	}

	// https://graphql.github.io/graphql-spec/June2018/#sec-Root-Operation-Types
	// > While any type can be the root operation type for a GraphQL operation, the type system definition language can
	// > omit the schema definition when the query, mutation, and subscription root types are named Query, Mutation,
	// > and Subscription respectively.
	if len(s.EntryPointNames) == 0 {
		if _, ok := s.Types["Query"]; ok {
			s.EntryPointNames["query"] = "Query"
		}
		if _, ok := s.Types["Mutation"]; ok {
			s.EntryPointNames["mutation"] = "Mutation"
		}
		if _, ok := s.Types["Subscription"]; ok {
			s.EntryPointNames["subscription"] = "Subscription"
		}
	}
	s.RootOperationTypes = make(map[string]ast.NamedType)
	for key, name := range s.EntryPointNames {
		t, ok := s.Types[name]
		if !ok {
			return errors.Errorf("type %q not found", name)
		}
		s.RootOperationTypes[key] = t
	}

	// Validate that @oneOf directive is only used on INPUT_OBJECT types
	for _, typeDef := range s.Types {
		switch t := typeDef.(type) {
		case *ast.ObjectTypeDefinition:
			if t.Directives.Get("oneOf") != nil {
				return errors.Errorf("directive \"@oneOf\" may only be used on INPUT_OBJECT types, not on %s", t.Name)
			}
		case *ast.InterfaceTypeDefinition:
			if t.Directives.Get("oneOf") != nil {
				return errors.Errorf("directive \"@oneOf\" may only be used on INPUT_OBJECT types, not on %s", t.Name)
			}
		case *ast.Union:
			if t.Directives.Get("oneOf") != nil {
				return errors.Errorf("directive \"@oneOf\" may only be used on INPUT_OBJECT types, not on %s", t.Name)
			}
		case *ast.EnumTypeDefinition:
			if t.Directives.Get("oneOf") != nil {
				return errors.Errorf("directive \"@oneOf\" may only be used on INPUT_OBJECT types, not on %s", t.Name)
			}
		case *ast.ScalarTypeDefinition:
			if t.Directives.Get("oneOf") != nil {
				return errors.Errorf("directive \"@oneOf\" may only be used on INPUT_OBJECT types, not on %s", t.Name)
			}
		}
	}

	// Interface types need validation: https://spec.graphql.org/draft/#sec-Interfaces.Interfaces-Implementing-Interfaces
	for _, typeDef := range s.Types {
		switch t := typeDef.(type) {
		case *ast.InterfaceTypeDefinition:
			seenIfaces := make(map[string]struct{}, len(t.Interfaces))
			for i, implements := range t.Interfaces {
				if _, ok := seenIfaces[implements.Name]; ok {
					return errors.Errorf("interface %q implements interface %q more than once", t.Name, implements.Name)
				}
				seenIfaces[implements.Name] = struct{}{}
				typ, ok := s.Types[implements.Name]
				if !ok {
					return errors.Errorf("interface %q not found", implements)
				}
				intf, ok := typ.(*ast.InterfaceTypeDefinition)
				if !ok {
					return errors.Errorf("type %q is not an interface", implements.Name)
				}

				for _, f := range intf.Fields.Names() {
					implField := t.Fields.Get(f)
					if implField == nil {
						return errors.Errorf("interface %q expects field %q but %q does not provide it", intf.Name, f, t.Name)
					}
					ifaceField := intf.Fields.Get(f)
					if err := validateImplementingFieldArguments(intf.Name, t.Name, "interface", ifaceField, implField); err != nil {
						return err
					}
					if ifaceField.Directives.Get("deprecated") == nil && implField.Directives.Get("deprecated") != nil {
						return errors.Errorf("interface %q field %q is not deprecated but implementing interface %q marks it as deprecated", intf.Name, f, t.Name)
					}
				}

				t.Interfaces[i] = intf
			}
		default:
			continue
		}
	}

	for _, obj := range s.Objects {
		obj.Interfaces = make([]*ast.InterfaceTypeDefinition, len(obj.InterfaceNames))
		if err := resolveDirectives(s, obj.Directives, "OBJECT"); err != nil {
			return err
		}
		for _, field := range obj.Fields {
			if err := resolveDirectives(s, field.Directives, "FIELD_DEFINITION"); err != nil {
				return err
			}
		}
		seenIfaces := make(map[string]struct{}, len(obj.InterfaceNames))
		for i, ifaceName := range obj.InterfaceNames {
			if _, ok := seenIfaces[ifaceName]; ok {
				return errors.Errorf("type %q implements interface %q more than once", obj.Name, ifaceName)
			}
			seenIfaces[ifaceName] = struct{}{}

			t, ok := s.Types[ifaceName]
			if !ok {
				return errors.Errorf("interface %q not found", ifaceName)
			}
			intf, ok := t.(*ast.InterfaceTypeDefinition)
			if !ok {
				return errors.Errorf("type %q is not an interface", ifaceName)
			}
			for _, f := range intf.Fields.Names() {
				implField := obj.Fields.Get(f)
				if implField == nil {
					return errors.Errorf("interface %q expects field %q but %q does not provide it", ifaceName, f, obj.Name)
				}
				ifaceField := intf.Fields.Get(f)
				if err := validateImplementingFieldArguments(ifaceName, obj.Name, "type", ifaceField, implField); err != nil {
					return err
				}
				if ifaceField.Directives.Get("deprecated") == nil && implField.Directives.Get("deprecated") != nil {
					return errors.Errorf("interface %q field %q is not deprecated but implementing type %q marks it as deprecated", ifaceName, f, obj.Name)
				}
			}
			obj.Interfaces[i] = intf
			intf.PossibleTypes = append(intf.PossibleTypes, obj)
		}
	}

	for _, union := range s.Unions {
		if err := resolveDirectives(s, union.Directives, "UNION"); err != nil {
			return err
		}
		union.UnionMemberTypes = make([]*ast.ObjectTypeDefinition, len(union.TypeNames))
		seenTypes := make(map[string]struct{}, len(union.TypeNames))
		for i, name := range union.TypeNames {
			if _, ok := seenTypes[name]; ok {
				return errors.Errorf("union type %q already declared in %q", name, union.Name)
			}
			seenTypes[name] = struct{}{}
			t, ok := s.Types[name]
			if !ok {
				return errors.Errorf("object type %q not found", name)
			}
			obj, ok := t.(*ast.ObjectTypeDefinition)
			if !ok {
				return errors.Errorf("type %q is not an object", name)
			}
			union.UnionMemberTypes[i] = obj
		}
	}

	for _, enum := range s.Enums {
		if err := resolveDirectives(s, enum.Directives, "ENUM"); err != nil {
			return err
		}
		for _, value := range enum.EnumValuesDefinition {
			if err := resolveDirectives(s, value.Directives, "ENUM_VALUE"); err != nil {
				return err
			}
		}
	}

	// Validate @oneOf input types and resolve directives on input objects
	for _, typeDef := range s.Types {
		input, ok := typeDef.(*ast.InputObject)
		if !ok {
			continue
		}

		if input.Directives.Get("oneOf") != nil {
			// @oneOf is only valid on INPUT_OBJECT types - check is implicit since we're checking InputObject type

			// Validate that input type has at least one field
			if len(input.Values) == 0 {
				return errors.Errorf("OneOf Input Object %q must define at least one field", input.Name)
			}

			// Validate that all fields are nullable (not NonNull)
			for _, field := range input.Values {
				if _, ok := field.Type.(*ast.NonNull); ok {
					return errors.Errorf("OneOf input field %s.%s must be nullable.", input.Name, field.Name.Name)
				}
			}

			// Validate that no fields have default values
			for _, field := range input.Values {
				if field.Default != nil {
					return errors.Errorf("OneOf input field %s.%s cannot have a default value.", input.Name, field.Name.Name)
				}
			}
		}

		// Resolve directives on input and input fields
		if err := resolveDirectives(s, input.Directives, "INPUT_OBJECT"); err != nil {
			return err
		}
		for _, field := range input.Values {
			if err := resolveDirectives(s, field.Directives, "INPUT_FIELD_DEFINITION"); err != nil {
				return err
			}
		}
	}

	if err := validateDefaultValues(s); err != nil {
		return err
	}

	s.SchemaString = schemaString

	return nil
}

func validateDefaultValues(s *ast.Schema) error {
	check := func(owner string, values ast.ArgumentsDefinition) error {
		for _, val := range values {
			if val.Default == nil {
				continue
			}
			if reason := validateConstValue(s, val.Default, val.Type); reason != "" {
				return errors.Errorf("%s %q has an invalid default value %s: %s", owner, val.Name.Name, val.Default, reason)
			}
		}
		return nil
	}
	for _, typeDef := range s.Types {
		switch t := typeDef.(type) {
		case *ast.ObjectTypeDefinition:
			for _, field := range t.Fields {
				if err := check("argument of "+t.Name+"."+field.Name, field.Arguments); err != nil {
					return err
				}
			}
		case *ast.InterfaceTypeDefinition:
			for _, field := range t.Fields {
				if err := check("argument of "+t.Name+"."+field.Name, field.Arguments); err != nil {
					return err
				}
			}
		case *ast.InputObject:
			if err := check("field of "+t.Name, t.Values); err != nil {
				return err
			}
		}
	}
	for _, directive := range s.Directives {
		if err := check("argument of @"+directive.Name, directive.Arguments); err != nil {
			return err
		}
	}
	return nil
}

func ParseSchema(schemaString string, useStringDescriptions bool) (*ast.Schema, error) {
	s := New()
	err := Parse(s, schemaString, useStringDescriptions)
	return s, err
}

func validateImplementingFieldArguments(interfaceName, implementerName, implementerKind string, ifaceField, implField *ast.FieldDefinition) error {
	for _, intfArg := range ifaceField.Arguments {
		implArg := implField.Arguments.Get(intfArg.Name.Name)
		if implArg == nil {
			return errors.Errorf("interface %q field %q expects argument %q but implementing %s %q does not provide it", interfaceName, ifaceField.Name, intfArg.Name.Name, implementerKind, implementerName)
		}
		if !typesEqual(intfArg.Type, implArg.Type) {
			return errors.Errorf("interface %q field %q argument %q has type %q but implementing %s %q defines type %q", interfaceName, ifaceField.Name, intfArg.Name.Name, intfArg.Type, implementerKind, implementerName, implArg.Type)
		}
	}

	for _, implArg := range implField.Arguments {
		if ifaceField.Arguments.Get(implArg.Name.Name) != nil {
			continue
		}
		if isRequiredArgument(implArg) {
			return errors.Errorf("interface %q field %q defines additional argument %q on implementing %s %q, but additional arguments must not be required", interfaceName, ifaceField.Name, implArg.Name.Name, implementerKind, implementerName)
		}
	}

	return nil
}

func isRequiredArgument(arg *ast.InputValueDefinition) bool {
	_, isNonNull := arg.Type.(*ast.NonNull)
	return isNonNull && arg.Default == nil
}

func typesEqual(a, b ast.Type) bool {
	switch at := a.(type) {
	case *ast.List:
		bt, ok := b.(*ast.List)
		return ok && typesEqual(at.OfType, bt.OfType)
	case *ast.NonNull:
		bt, ok := b.(*ast.NonNull)
		return ok && typesEqual(at.OfType, bt.OfType)
	default:
		return a == b
	}
}

func validateEnumValues(enum *ast.EnumTypeDefinition) error {
	seen := make(map[string]struct{}, len(enum.EnumValuesDefinition))
	for _, v := range enum.EnumValuesDefinition {
		if _, ok := seen[v.EnumValue]; ok {
			return fmt.Errorf("enum value %q already declared in %q", v.EnumValue, enum.Name)
		}
		seen[v.EnumValue] = struct{}{}
	}
	return nil
}

func mergeExtensions(s *ast.Schema) error {
	objIfaces := make(map[*ast.ObjectTypeDefinition]map[string]struct{})
	unionMembers := make(map[*ast.Union]map[string]struct{})
	for _, ext := range s.Extensions {
		typ := s.Types[ext.Type.TypeName()]
		if typ == nil {
			return fmt.Errorf("trying to extend unknown type %q", ext.Type.TypeName())
		}

		if typ.Kind() != ext.Type.Kind() {
			return fmt.Errorf("trying to extend type %q with type %q", typ.Kind(), ext.Type.Kind())
		}

		switch og := typ.(type) {
		case *ast.ObjectTypeDefinition:
			e := ext.Type.(*ast.ObjectTypeDefinition)
			og.Directives = append(og.Directives, e.Directives...)

			for _, field := range e.Fields {
				if og.Fields.Get(field.Name) != nil {
					return fmt.Errorf("extended field %q already exists", field.Name)
				}
			}
			og.Fields = append(og.Fields, e.Fields...)

			seen, ok := objIfaces[og]
			if !ok {
				seen = make(map[string]struct{}, len(og.InterfaceNames))
				for _, name := range og.InterfaceNames {
					seen[name] = struct{}{}
				}
				objIfaces[og] = seen
			}
			for _, name := range e.InterfaceNames {
				if _, ok := seen[name]; ok {
					return fmt.Errorf("interface %q implemented in the extension is already implemented in %q", name, og.Name)
				}
				seen[name] = struct{}{}
			}
			og.InterfaceNames = append(og.InterfaceNames, e.InterfaceNames...)

		case *ast.InputObject:
			e := ext.Type.(*ast.InputObject)
			og.Directives = append(og.Directives, e.Directives...)

			for _, field := range e.Values {
				if og.Values.Get(field.Name.Name) != nil {
					return fmt.Errorf("extended field %q already exists", field.Name.Name)
				}
			}
			og.Values = append(og.Values, e.Values...)

		case *ast.InterfaceTypeDefinition:
			e := ext.Type.(*ast.InterfaceTypeDefinition)
			og.Directives = append(og.Directives, e.Directives...)

			for _, field := range e.Fields {
				if og.Fields.Get(field.Name) != nil {
					return fmt.Errorf("extended field %s already exists", field.Name)
				}
			}
			og.Fields = append(og.Fields, e.Fields...)
			og.Interfaces = append(og.Interfaces, e.Interfaces...)

		case *ast.Union:
			e := ext.Type.(*ast.Union)
			og.Directives = append(og.Directives, e.Directives...)

			seen, ok := unionMembers[og]
			if !ok {
				seen = make(map[string]struct{}, len(og.TypeNames))
				for _, name := range og.TypeNames {
					seen[name] = struct{}{}
				}
				unionMembers[og] = seen
			}
			for _, name := range e.TypeNames {
				if _, ok := seen[name]; ok {
					return fmt.Errorf("union type %q already declared in %q", name, og.Name)
				}
				seen[name] = struct{}{}
			}
			og.TypeNames = append(og.TypeNames, e.TypeNames...)

		case *ast.EnumTypeDefinition:
			e := ext.Type.(*ast.EnumTypeDefinition)
			og.Directives = append(og.Directives, e.Directives...)

			if err := validateEnumValues(e); err != nil {
				return err
			}
			for _, en := range e.EnumValuesDefinition {
				for _, on := range og.EnumValuesDefinition {
					if on.EnumValue == en.EnumValue {
						return fmt.Errorf("enum value %q already declared in %q", on.EnumValue, og.Name)
					}
				}
			}
			og.EnumValuesDefinition = append(og.EnumValuesDefinition, e.EnumValuesDefinition...)
		default:
			return fmt.Errorf(`unexpected %q, expecting "schema", "type", "enum", "interface", "union" or "input"`, og.TypeName())
		}
	}

	return nil
}

func resolveNamedType(s *ast.Schema, t ast.NamedType) error {
	switch t := t.(type) {
	case *ast.ObjectTypeDefinition:
		if len(t.Fields) == 0 {
			return errors.Errorf("object type %q must define one or more fields", t.Name)
		}
		for _, f := range t.Fields {
			if err := resolveField(s, f); err != nil {
				return err
			}
		}
	case *ast.InterfaceTypeDefinition:
		if len(t.Fields) == 0 {
			return errors.Errorf("interface type %q must define one or more fields", t.Name)
		}
		for _, f := range t.Fields {
			if err := resolveField(s, f); err != nil {
				return err
			}
		}
		if err := resolveDirectives(s, t.Directives, "INTERFACE"); err != nil {
			return err
		}
	case *ast.InputObject:
		if len(t.Values) == 0 {
			return errors.Errorf("input object type %q must define one or more fields", t.Name)
		}
		if err := resolveInputObject(s, t.Values, "INPUT_FIELD_DEFINITION"); err != nil {
			return err
		}
		if err := resolveDirectives(s, t.Directives, "INPUT_OBJECT"); err != nil {
			return err
		}
	case *ast.ScalarTypeDefinition:
		if err := resolveDirectives(s, t.Directives, "SCALAR"); err != nil {
			return err
		}
	}
	return nil
}

func validateInputObjectCycles(s *ast.Schema) error {
	visited := make(map[*ast.InputObject]bool)
	active := make(map[*ast.InputObject]int)
	var path []string
	var visit func(*ast.InputObject) error
	visit = func(in *ast.InputObject) error {
		active[in] = len(path)
		for _, field := range in.Values {
			nonNull, ok := field.Type.(*ast.NonNull)
			if !ok {
				continue
			}
			next, ok := nonNull.OfType.(*ast.InputObject)
			if !ok {
				continue
			}
			path = append(path, field.Name.Name)
			if start, ok := active[next]; ok {
				return errors.Errorf("Cannot reference Input Object %q within itself through a series of non-null fields: %q", next.Name, strings.Join(path[start:], "."))
			}
			if !visited[next] {
				if err := visit(next); err != nil {
					return err
				}
			}
			path = path[:len(path)-1]
		}
		delete(active, in)
		visited[in] = true
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(s.Types)) {
		if in, ok := s.Types[name].(*ast.InputObject); ok && !visited[in] {
			if err := visit(in); err != nil {
				return err
			}
		}
	}
	return nil
}

func resolveField(s *ast.Schema, f *ast.FieldDefinition) error {
	t, err := common.ResolveType(f.Type, s.Resolve)
	if err != nil {
		return err
	}
	if err := validateOutputType(t); err != nil {
		return errors.Errorf("field %q: %s", f.Name, err)
	}
	f.Type = t
	if err := resolveDirectives(s, f.Directives, "FIELD_DEFINITION"); err != nil {
		return err
	}
	return resolveInputObject(s, f.Arguments, "ARGUMENT_DEFINITION")
}

func namedType(t ast.Type) ast.Type {
	for {
		switch wrapped := t.(type) {
		case *ast.List:
			t = wrapped.OfType
		case *ast.NonNull:
			t = wrapped.OfType
		default:
			return t
		}
	}
}

func validateInputType(t ast.Type) error {
	switch namedType(t).(type) {
	case *ast.ScalarTypeDefinition, *ast.EnumTypeDefinition, *ast.InputObject:
		return nil
	default:
		return fmt.Errorf("type %q is not an input type", t)
	}
}

func validateOutputType(t ast.Type) error {
	switch namedType(t).(type) {
	case *ast.ScalarTypeDefinition, *ast.EnumTypeDefinition, *ast.ObjectTypeDefinition, *ast.InterfaceTypeDefinition, *ast.Union:
		return nil
	default:
		return fmt.Errorf("type %q is not an output type", t)
	}
}

func resolveDirectives(s *ast.Schema, directives ast.DirectiveList, loc string) error {
	alreadySeenNonRepeatable := make(map[string]struct{})
	for _, d := range directives {
		dirName := d.Name.Name
		dd, ok := s.Directives[dirName]
		if !ok {
			return errors.Errorf("directive %q not found", dirName)
		}
		validLoc := slices.Contains(dd.Locations, loc)
		if !validLoc {
			return errors.Errorf("invalid location %q for directive %q (must be one of %v)", loc, dirName, dd.Locations)
		}
		for _, arg := range d.Arguments {
			argDef := dd.Arguments.Get(arg.Name.Name)
			if argDef == nil {
				return errors.Errorf("invalid argument %q for directive %q", arg.Name.Name, dirName)
			}
			if reason := validateConstValue(s, arg.Value, argDef.Type); reason != "" {
				return errors.Errorf("invalid value %s for argument %q of directive %q: %s", arg.Value, arg.Name.Name, dirName, reason)
			}
		}
		for _, arg := range dd.Arguments {
			if _, ok := d.Arguments.Get(arg.Name.Name); ok {
				continue
			}
			if arg.Default != nil {
				d.Arguments = append(d.Arguments, &ast.Argument{Name: arg.Name, Value: arg.Default})
				continue
			}
			if _, required := arg.Type.(*ast.NonNull); required {
				return errors.Errorf("argument %q of directive %q is required", arg.Name.Name, dirName)
			}
			// Optional arguments without a default stay absent: there is no
			// value to fill in, and a nil argument would be rejected as invalid
			// the next time these directives are resolved.
		}

		if dd.Repeatable {
			continue
		}
		if _, seen := alreadySeenNonRepeatable[dirName]; seen {
			return errors.Errorf(`non repeatable directive %q can not be repeated. Consider adding "repeatable".`, dirName)
		}
		alreadySeenNonRepeatable[dirName] = struct{}{}
	}
	return nil
}

func validateConstValue(s *ast.Schema, value ast.Value, t ast.Type) string {
	if value == nil {
		return fmt.Sprintf("expected value of type %q, found no value", t)
	}

	resolvedType, err := common.ResolveType(t, s.Resolve)
	if err != nil {
		return err.Error()
	}
	t = resolvedType

	_, isNull := value.(*ast.NullValue)
	if nonNull, ok := t.(*ast.NonNull); ok {
		if isNull {
			return fmt.Sprintf("expected value of type %q, found null", t)
		}
		t = nonNull.OfType
	}
	if isNull {
		return ""
	}

	switch t := t.(type) {
	case *ast.List:
		list, ok := value.(*ast.ListValue)
		if !ok {
			return validateConstValue(s, value, t.OfType)
		}
		for _, entry := range list.Values {
			if reason := validateConstValue(s, entry, t.OfType); reason != "" {
				return reason
			}
		}
		return ""

	case *ast.InputObject:
		object, ok := value.(*ast.ObjectValue)
		if !ok {
			return fmt.Sprintf("expected value of type %q, found %s", t, value)
		}
		provided := make(map[string]struct{}, len(object.Fields))
		for _, field := range object.Fields {
			if _, exists := provided[field.Name.Name]; exists {
				return fmt.Sprintf("field %q is provided more than once", field.Name.Name)
			}
			inputField := t.Values.Get(field.Name.Name)
			if inputField == nil {
				return fmt.Sprintf("field %q is not defined by type %q", field.Name.Name, t.Name)
			}
			if reason := validateConstValue(s, field.Value, inputField.Type); reason != "" {
				return reason
			}
			provided[field.Name.Name] = struct{}{}
		}
		for _, inputField := range t.Values {
			if _, ok := provided[inputField.Name.Name]; ok {
				continue
			}
			if _, required := inputField.Type.(*ast.NonNull); required && inputField.Default == nil {
				return fmt.Sprintf("field %q of required type %q was not provided", t.Name+"."+inputField.Name.Name, inputField.Type)
			}
		}
		if t.Directives.Get("oneOf") != nil {
			if len(object.Fields) != 1 {
				return fmt.Sprintf("OneOf input object %q must specify exactly one field", t.Name)
			}
			if _, isNull := object.Fields[0].Value.(*ast.NullValue); isNull {
				return fmt.Sprintf("field %q must be non-null", t.Name+"."+object.Fields[0].Name.Name)
			}
		}
		return ""

	case *ast.EnumTypeDefinition:
		if literal, ok := value.(*ast.PrimitiveValue); ok && literal.Type == scanner.Ident {
			for _, option := range t.EnumValuesDefinition {
				if option.EnumValue == literal.Text {
					return ""
				}
			}
		}
		return fmt.Sprintf("enum %q cannot represent value %s", t.Name, value)

	case *ast.ScalarTypeDefinition:
		switch t.Name {
		case "Int", "Float", "String", "Boolean", "ID":
		default:
			return ""
		}
		literal, ok := value.(*ast.PrimitiveValue)
		if !ok {
			return fmt.Sprintf("expected value of type %q, found %s", t, value)
		}
		var valid bool
		switch t.Name {
		case "Int":
			if literal.Type == scanner.Int {
				_, err := strconv.ParseInt(literal.Text, 10, 32)
				valid = err == nil
			}
		case "Float":
			if literal.Type == scanner.Int || literal.Type == scanner.Float {
				_, err := strconv.ParseFloat(literal.Text, 64)
				valid = err == nil
			}
		case "String":
			valid = literal.Type == scanner.String
		case "Boolean":
			valid = literal.Type == scanner.Ident && (literal.Text == "true" || literal.Text == "false")
		case "ID":
			valid = literal.Type == scanner.String
			if literal.Type == scanner.Int {
				_, err := strconv.ParseInt(literal.Text, 10, 32)
				valid = err == nil
			}
		}
		if !valid {
			return fmt.Sprintf("%s cannot represent value %s", t.Name, value)
		}
		return ""
	}

	return fmt.Sprintf("expected value of type %q, found %s", t, value)
}

func resolveInputObject(s *ast.Schema, values ast.ArgumentsDefinition, loc string) error {
	for _, v := range values {
		t, err := common.ResolveType(v.Type, s.Resolve)
		if err != nil {
			return err
		}
		if err := validateInputType(t); err != nil {
			return errors.Errorf("input value %q: %s", v.Name.Name, err)
		}
		v.Type = t

		if err := resolveDirectives(s, v.Directives, loc); err != nil {
			return err
		}

	}
	return nil
}

func parseSchema(s *ast.Schema, l *common.Lexer) {
	l.ConsumeWhitespace()

	typeNames := make(map[string]struct{})
	dirNames := make(map[string]struct{})
	addType := func(t ast.NamedType, loc errors.Location) {
		name := t.TypeName()
		if _, ok := typeNames[name]; ok {
			l.SyntaxErrorAt(fmt.Sprintf("type %q already declared", name), loc)
		}
		typeNames[name] = struct{}{}
		s.Types[name] = t
	}

	for l.Peek() != scanner.EOF {
		hasStringDesc := l.Peek() == scanner.String
		descLoc := l.Location()
		desc, descIsSet := l.ConsumeDescription()
		switch x := l.ConsumeIdent(); x {

		case "schema":
			s.Present = true
			s.Loc = l.Location()
			s.Desc = desc
			s.SchemaDefinition.Directives = common.ParseDirectives(l, true)
			parseSchemaOperationTypes(s, l)

		case "type":
			obj := parseObjectDef(l)
			obj.Desc = desc
			obj.DescIsSet = descIsSet
			addType(obj, obj.Loc)
			s.Objects = append(s.Objects, obj)

		case "interface":
			iface := parseInterfaceDef(l)
			iface.Desc = desc
			iface.DescIsSet = descIsSet
			addType(iface, iface.Loc)

		case "union":
			union := parseUnionDef(l)
			union.Desc = desc
			union.DescIsSet = descIsSet
			addType(union, union.Loc)
			s.Unions = append(s.Unions, union)

		case "enum":
			enum := parseEnumDef(l)
			enum.Desc = desc
			enum.DescIsSet = descIsSet
			addType(enum, enum.Loc)
			s.Enums = append(s.Enums, enum)

		case "input":
			input := parseInputDef(l)
			input.Desc = desc
			input.DescIsSet = descIsSet
			addType(input, input.Loc)

		case "scalar":
			loc := l.Location()
			name := l.ConsumeIdent()
			directives := common.ParseDirectives(l, true)
			addType(&ast.ScalarTypeDefinition{Name: name, Desc: desc, DescIsSet: descIsSet, Directives: directives, Loc: loc}, loc)

		case "directive":
			directive := parseDirectiveDef(l)
			directive.Desc = desc
			directive.DescIsSet = descIsSet
			if _, ok := dirNames[directive.Name]; ok {
				l.SyntaxErrorAt(fmt.Sprintf("directive %q already declared", "@"+directive.Name), directive.Loc)
			}
			dirNames[directive.Name] = struct{}{}
			s.Directives[directive.Name] = directive

		case "extend":
			if hasStringDesc {
				l.SyntaxErrorAt("descriptions are not allowed on type system extensions", descLoc)
			}
			parseExtension(s, l)

		default:
			l.SyntaxError(fmt.Sprintf(`unexpected %q, expecting "schema", "type", "enum", "interface", "union", "input", "scalar" or "directive"`, x))
		}
	}
}

func parseObjectDef(l *common.Lexer) *ast.ObjectTypeDefinition {
	return parseObject(l, false)
}

func parseObject(l *common.Lexer, isExtension bool) *ast.ObjectTypeDefinition {
	object := &ast.ObjectTypeDefinition{Loc: l.Location(), Name: l.ConsumeIdent()}

	if l.PeekIdent() == "implements" {
		l.ConsumeKeyword("implements")
		if l.Peek() == '&' {
			l.ConsumeToken('&')
		}
		object.InterfaceNames = append(object.InterfaceNames, l.ConsumeIdent())

		for l.Peek() == '&' {
			l.ConsumeToken('&')
			object.InterfaceNames = append(object.InterfaceNames, l.ConsumeIdent())
		}
	}

	if l.Peek() == '@' {
		object.Directives = append(object.Directives, common.ParseDirectives(l, true)...)
	}

	if !isExtension || l.Peek() == '{' || (len(object.InterfaceNames) == 0 && len(object.Directives) == 0) {
		l.ConsumeToken('{')
		object.Fields = parseFieldsDef(l)
		l.ConsumeToken('}')
	}

	return object
}

func parseInterfaceDef(l *common.Lexer) *ast.InterfaceTypeDefinition {
	i := &ast.InterfaceTypeDefinition{Loc: l.Location(), Name: l.ConsumeIdent()}

	if l.Peek() == scanner.Ident {
		l.ConsumeKeyword("implements")
		i.Interfaces = append(i.Interfaces, &ast.InterfaceTypeDefinition{Name: l.ConsumeIdent()})

		for l.Peek() == '&' {
			l.ConsumeToken('&')
			i.Interfaces = append(i.Interfaces, &ast.InterfaceTypeDefinition{Name: l.ConsumeIdent()})
		}
	}

	i.Directives = common.ParseDirectives(l, true)

	l.ConsumeToken('{')
	i.Fields = parseFieldsDef(l)
	l.ConsumeToken('}')

	return i
}

func parseUnionDef(l *common.Lexer) *ast.Union {
	union := &ast.Union{Loc: l.Location(), Name: l.ConsumeIdent()}

	union.Directives = common.ParseDirectives(l, true)
	l.ConsumeToken('=')
	if l.Peek() == '|' {
		l.ConsumeToken('|')
	}
	union.TypeNames = []string{l.ConsumeIdent()}
	for l.Peek() == '|' {
		l.ConsumeToken('|')
		union.TypeNames = append(union.TypeNames, l.ConsumeIdent())
	}

	return union
}

func parseInputDef(l *common.Lexer) *ast.InputObject {
	i := &ast.InputObject{}
	i.Loc = l.Location()
	i.Name = l.ConsumeIdent()
	i.Directives = common.ParseDirectives(l, true)
	l.ConsumeToken('{')
	seen := make(map[string]struct{})
	for l.Peek() != '}' {
		v := common.ParseInputValue(l)
		// https://spec.graphql.org/September2025/#sec-Input-Objects.Type-Validation
		// > The input field must have a unique name within that Input Object type; no two input fields may share the same name.
		if _, ok := seen[v.Name.Name]; ok {
			l.SyntaxErrorAt(fmt.Sprintf("field %q already declared", v.Name.Name), v.Name.Loc)
		}
		seen[v.Name.Name] = struct{}{}
		i.Values = append(i.Values, v)
	}
	l.ConsumeToken('}')
	return i
}

func parseEnumDef(l *common.Lexer) *ast.EnumTypeDefinition {
	enum := &ast.EnumTypeDefinition{Loc: l.Location(), Name: l.ConsumeIdent()}

	enum.Directives = common.ParseDirectives(l, true)
	l.ConsumeToken('{')
	for l.Peek() != '}' {
		desc, descIsSet := l.ConsumeDescription()
		v := &ast.EnumValueDefinition{
			Desc:       desc,
			DescIsSet:  descIsSet,
			Loc:        l.Location(),
			EnumValue:  l.ConsumeIdent(),
			Directives: common.ParseDirectives(l, true),
		}
		switch v.EnumValue {
		case "true", "false", "null":
			l.SyntaxErrorAt(fmt.Sprintf("enum value %q is reserved and cannot be used", v.EnumValue), v.Loc)
		}

		enum.EnumValuesDefinition = append(enum.EnumValuesDefinition, v)
	}
	l.ConsumeToken('}')
	return enum
}

func parseDirectiveDef(l *common.Lexer) *ast.DirectiveDefinition {
	l.ConsumeToken('@')
	loc := l.Location()
	d := &ast.DirectiveDefinition{Name: l.ConsumeIdent(), Loc: loc}

	if l.Peek() == '(' {
		l.ConsumeToken('(')
		for l.Peek() != ')' {
			v := common.ParseInputValue(l)
			d.Arguments = append(d.Arguments, v)
		}
		l.ConsumeToken(')')
	}

	switch x := l.ConsumeIdent(); x {
	case "on":
		// no-op; Go doesn't fallthrough by default
	case "repeatable":
		d.Repeatable = true
		l.ConsumeKeyword("on")
	default:
		l.SyntaxError(fmt.Sprintf(`unexpected %q, expecting "on" or "repeatable"`, x))
	}

	for {
		loc := l.ConsumeIdent()
		if _, ok := legalDirectiveLocationNames[loc]; !ok {
			l.SyntaxError(fmt.Sprintf("%q is not a legal directive location (options: %v)", loc, legalDirectiveLocationNames))
		}
		d.Locations = append(d.Locations, loc)
		if l.Peek() != '|' {
			break
		}
		l.ConsumeToken('|')
	}
	return d
}

func parseSchemaOperationTypes(s *ast.Schema, l *common.Lexer) {
	l.ConsumeToken('{')
	for l.Peek() != '}' {
		ident := l.ConsumeIdentWithLoc()
		l.ConsumeToken(':')
		typ := l.ConsumeIdent()
		if _, ok := s.EntryPointNames[ident.Name]; ok {
			l.SyntaxErrorAt(fmt.Sprintf("there can be only one %q type in schema", ident.Name), ident.Loc)
		}
		s.EntryPointNames[ident.Name] = typ
	}
	l.ConsumeToken('}')
}

func parseExtension(s *ast.Schema, l *common.Lexer) {
	loc := l.Location()
	switch x := l.ConsumeIdent(); x {
	case "schema":
		s.Present = true
		s.SchemaDefinition.Directives = append(s.SchemaDefinition.Directives, common.ParseDirectives(l, true)...)
		if l.Peek() == '{' { // in schema extensions the body is optional
			parseSchemaOperationTypes(s, l)
		}

	case "type":
		obj := parseObject(l, true)
		s.Extensions = append(s.Extensions, &ast.Extension{Type: obj, Loc: loc})

	case "interface":
		iface := parseInterfaceDef(l)
		s.Extensions = append(s.Extensions, &ast.Extension{Type: iface, Loc: loc})

	case "union":
		union := parseUnionDef(l)
		s.Extensions = append(s.Extensions, &ast.Extension{Type: union, Loc: loc})

	case "enum":
		enum := parseEnumDef(l)
		s.Extensions = append(s.Extensions, &ast.Extension{Type: enum, Loc: loc})

	case "input":
		input := parseInputDef(l)
		s.Extensions = append(s.Extensions, &ast.Extension{Type: input, Loc: loc})

	default:
		// TODO: Add ScalarTypeDefinition when adding directives
		l.SyntaxError(fmt.Sprintf(`unexpected %q, expecting "schema", "type", "enum", "interface", "union" or "input"`, x))
	}
}

func parseFieldsDef(l *common.Lexer) ast.FieldsDefinition {
	var fields ast.FieldsDefinition
	seen := make(map[string]struct{})
	for l.Peek() != '}' {
		f := &ast.FieldDefinition{}
		f.Desc, f.DescIsSet = l.ConsumeDescription()
		f.Loc = l.Location()
		f.Name = l.ConsumeIdent()
		// https://spec.graphql.org/September2025/#sec-Objects.Type-Validation
		// > The field must have a unique name within that Object type; no two fields may share the same name.
		// The same rule applies to interfaces: https://spec.graphql.org/September2025/#sec-Interfaces.Type-Validation
		if _, ok := seen[f.Name]; ok {
			l.SyntaxErrorAt(fmt.Sprintf("field %q already declared", f.Name), f.Loc)
		}
		seen[f.Name] = struct{}{}
		if l.Peek() == '(' {
			l.ConsumeToken('(')
			for l.Peek() != ')' {
				f.Arguments = append(f.Arguments, common.ParseInputValue(l))
			}
			l.ConsumeToken(')')
		}
		l.ConsumeToken(':')
		f.Type = common.ParseType(l)
		f.Directives = common.ParseDirectives(l, true)
		fields = append(fields, f)
	}
	return fields
}

var legalDirectiveLocationNames = map[string]struct{}{
	"SCHEMA":                 {},
	"SCALAR":                 {},
	"OBJECT":                 {},
	"FIELD_DEFINITION":       {},
	"ARGUMENT_DEFINITION":    {},
	"INTERFACE":              {},
	"UNION":                  {},
	"ENUM":                   {},
	"ENUM_VALUE":             {},
	"INPUT_OBJECT":           {},
	"INPUT_FIELD_DEFINITION": {},
	"QUERY":                  {},
	"MUTATION":               {},
	"SUBSCRIPTION":           {},
	"FIELD":                  {},
	"FRAGMENT_DEFINITION":    {},
	"FRAGMENT_SPREAD":        {},
	"INLINE_FRAGMENT":        {},
	"VARIABLE_DEFINITION":    {},
}
