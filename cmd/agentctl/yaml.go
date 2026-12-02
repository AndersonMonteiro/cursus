package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"go.yaml.in/yaml/v3"
)

const (
	tagString    = "!!str"
	tagTimestamp = "!!timestamp"
	tagMerge     = "!!merge"
)

// yamlToJSON is the only place that reads YAML, so replacing the library
// changes this file alone. It checks no rule of the format of the document.
func yamlToJSON(src []byte) ([]byte, error) {
	dec := yaml.NewDecoder(bytes.NewReader(src))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the file holds no YAML document")
		}
		return nil, err
	}
	var next yaml.Node
	if err := dec.Decode(&next); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("the file holds more than one YAML document")
	}

	if err := asWritten(&doc); err != nil {
		return nil, err
	}
	var value any
	if err := doc.Decode(&value); err != nil {
		return nil, err
	}
	out, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("a value cannot be written as JSON: %w", err)
	}
	return out, nil
}

// The library reads an unquoted date as a time, which JSON would write in
// another notation, and a key such as 200 as a number. Both stay as written.
func asWritten(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == tagTimestamp {
		n.Tag = tagString
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			key := n.Content[i]
			if key.Kind != yaml.ScalarNode {
				return fmt.Errorf("line %d: a key that is not a scalar cannot be written as JSON", key.Line)
			}
			if tag := key.ShortTag(); tag != tagString && tag != tagMerge {
				key.Tag = tagString
			}
		}
	}
	for _, child := range n.Content {
		if err := asWritten(child); err != nil {
			return err
		}
	}
	return nil
}
