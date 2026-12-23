// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package toolsconfig

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/alibaba/open-code-review/internal/llm"
)

func WithComparisonSides(definitions []llm.ToolDef) ([]llm.ToolDef, error) {
	return withCodeAccessSides(definitions, "comparison", false)
}

func WithZGComparisonSides(definitions []llm.ToolDef) ([]llm.ToolDef, error) {
	return withCodeAccessSides(definitions, "comparison", true)
}

func WithSnapshotSides(definitions []llm.ToolDef) ([]llm.ToolDef, error) {
	return withCodeAccessSides(definitions, "snapshot", false)
}

func isZGTool(name string) bool {
	return name == "zvec_grep_rg" || name == "zvec_grep_find_definition"
}

func withCodeAccessSides(definitions []llm.ToolDef, source string, zg bool) ([]llm.ToolDef, error) {
	result := append([]llm.ToolDef(nil), definitions...)
	for index, definition := range result {
		name := definition.Function.Name
		if name != "file_read" && name != "file_find" && !(zg && isZGTool(name)) {
			continue
		}
		updated, err := comparisonDefinition(definition.Function, source)
		if err != nil {
			return nil, fmt.Errorf("add comparison sides to %s: %w", name, err)
		}
		result[index].Function = updated
	}
	return result, nil
}

func comparisonDefinition(function llm.FunctionDef, source string) (llm.FunctionDef, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(function.RawDefinition, &fields); err != nil {
		return llm.FunctionDef{}, err
	}
	var parameters map[string]json.RawMessage
	if err := json.Unmarshal(fields["parameters"], &parameters); err != nil {
		return llm.FunctionDef{}, err
	}
	properties := bytes.TrimSpace(parameters["properties"])
	var propertyMap map[string]json.RawMessage
	if err := json.Unmarshal(properties, &propertyMap); err != nil {
		return llm.FunctionDef{}, err
	}
	if propertyMap == nil {
		return llm.FunctionDef{}, fmt.Errorf("parameters.properties must be an object")
	}
	if _, exists := propertyMap["side"]; exists {
		return llm.FunctionDef{}, fmt.Errorf("side is already defined")
	}
	updatedProperties := append([]byte(nil), properties[:len(properties)-1]...)
	if len(propertyMap) > 0 {
		updatedProperties = append(updatedProperties, ',')
	}
	zgTool := isZGTool(function.Name)
	sideDescription := "The side of the current comparison to access. Defaults to new. Paths and line numbers belong to the selected side."
	if zgTool {
		sideDescription = "Defaults to new (reviewed code). Use old to search the code before the change."
	}
	updatedProperties = fmt.Appendf(updatedProperties, `"side":{"type":"string","enum":["new","old"],"description":%q}}`, sideDescription)
	parameters["properties"] = updatedProperties
	fields["parameters"], _ = json.Marshal(parameters)
	description := strings.ReplaceAll(function.Description,
		"This tool can only read file content from the modified version (after changes) in git diff.",
		"This tool reads either side of the current comparison.")
	if source == "snapshot" {
		description += "\n\nOmit side or use side=new for the captured workspace snapshot, not the live working tree or the index. Use side=old for HEAD frozen at admission, or the empty tree before the first commit. Use the path on the selected side for renames."
	} else if !zgTool {
		description += "\n\nOmit side or use side=new for the reviewed new version. Use side=old for the frozen comparison base, not the current target branch tip. For renamed files, use the path on the selected side; paths are not automatically translated. An empty old tree contains no files."
	}
	fields["description"], _ = json.Marshal(description)
	raw, err := json.Marshal(fields)
	if err != nil {
		return llm.FunctionDef{}, err
	}
	var updated llm.FunctionDef
	if err := json.Unmarshal(raw, &updated); err != nil {
		return llm.FunctionDef{}, err
	}
	updated.RawDefinition = raw
	return updated, nil
}
