package strictjson

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
)

// Object 按原文顺序逐个读取 JSON 对象里的名字和值，并交给 visit 处理。
// allowed 为 nil 时允许任意名字，但同一个名字仍不能出现两次。
func Object(raw []byte, allowed []string, visit func(string, json.RawMessage) error) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	token, err := d.Token()
	if err != nil {
		return err
	}
	if token != json.Delim('{') {
		return fmt.Errorf("expected a JSON object")
	}
	seen := make(map[string]bool)
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return err
		}
		key := token.(string) // JSON 对象里的名字一定是字符串，其他类型已被读取器拒绝。
		if seen[key] {
			return fmt.Errorf("duplicate key %q", key)
		}
		seen[key] = true
		if allowed != nil && !slices.Contains(allowed, key) {
			return fmt.Errorf("unknown key %q", key)
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		if bytes.Equal(value, []byte("null")) {
			return fmt.Errorf("%s: null is not allowed", key)
		}
		if err := visit(key, value); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	if _, err := d.Token(); err != nil {
		return err
	}
	// 一个对象读完后只允许空白，不能再跟一个对象或其他内容。
	if _, err := d.Token(); err != io.EOF {
		return fmt.Errorf("unexpected trailing content")
	}
	return nil
}
