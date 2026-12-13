package parameter

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
)

const ContractAnnotation = "workflows.argoproj.io/parameter-contract"

type Rule struct {
	Type      string              `json:"type"`
	Required  bool                `json:"required"`
	Enum      []string            `json:"enum"`
	DependsOn string              `json:"dependsOn"`
	Choices   map[string][]string `json:"choices"`
}

// ValidateContract never fetches suggestions or includes a submitted value in an error.
func ValidateContract(annotations map[string]string, defaults, overrides []wfv1.Parameter) error {
	raw, ok := annotations[ContractAnnotation]
	if !ok {
		return nil
	}
	invalid := errors.New("invalid parameter contract")
	rules := map[string]*Rule{}
	// encoding/json otherwise accepts unknown casing and null scalar fields.
	var shape map[string]map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &shape) != nil {
		return invalid
	}
	for name, fields := range shape {
		if name == "" || fields == nil {
			return invalid
		}
		for k, v := range fields {
			if !slices.Contains([]string{"type", "required", "enum", "dependsOn", "choices"}, k) || string(v) == "null" || (k == "type" || k == "dependsOn") && string(v) == `""` {
				return invalid
			}
		}
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&rules) != nil || rules == nil || d.Decode(new(any)) != io.EOF {
		return invalid
	}
	values := map[string]string{}
	declared := map[string]bool{}
	for _, set := range [][]wfv1.Parameter{defaults, overrides} {
		seen := map[string]bool{}
		for _, p := range set {
			if seen[p.Name] {
				return errors.New("duplicate parameter")
			}
			seen[p.Name] = true
			declared[p.Name] = true
			if p.ValueFrom != nil {
				if _, constrained := rules[p.Name]; constrained {
					return invalid
				}
				continue
			}
			if p.Value != nil {
				values[p.Name] = p.Value.String()
			} else if p.Default != nil {
				values[p.Name] = p.Default.String()
			}
		}
	}
	for name, rule := range rules {
		if rule == nil || !declared[name] || !slices.Contains([]string{"", "string", "boolean", "integer", "reference"}, rule.Type) || (rule.DependsOn == "") != (rule.Choices == nil) || (rule.DependsOn != "" && (!declared[rule.DependsOn] || rule.DependsOn == name)) {
			return invalid
		}
		if rule.Type == "reference" && len(rule.Enum) == 0 {
			return invalid
		}
		for _, options := range rule.Choices {
			if options == nil {
				return invalid
			}
		}
	}
	// A dependency cycle leaves every selector waiting for an answer.
	checked := map[string]bool{}
	for name := range rules {
		visiting := map[string]bool{}
		for key := name; key != "" && rules[key] != nil && !checked[key]; key = rules[key].DependsOn {
			if visiting[key] {
				return invalid
			}
			visiting[key] = true
		}
		for key := range visiting {
			checked[key] = true
		}
	}
	for name, rule := range rules {
		v := values[name]
		if v == "" {
			if rule.Required {
				return fmt.Errorf("parameter %s is required", name)
			}
			continue
		}
		switch rule.Type {
		case "boolean":
			if v != "true" && v != "false" {
				return fmt.Errorf("parameter %s must be true or false", name)
			}
		case "integer":
			if _, err := strconv.ParseInt(v, 10, 64); err != nil {
				return fmt.Errorf("parameter %s must be an integer", name)
			}
		}
		if (rule.Enum != nil && !slices.Contains(rule.Enum, v)) || (rule.DependsOn != "" && (values[rule.DependsOn] == "" || !slices.Contains(rule.Choices[values[rule.DependsOn]], v))) {
			return fmt.Errorf("select a permitted value for parameter %s", name)
		}
	}
	return nil
}
