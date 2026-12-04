package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/viktorxia/immkv"
	"github.com/viktorxia/immkv_anno/internal/strictjson"
)

var (
	prefixPattern  = regexp.MustCompile(`^[A-Za-z0-9_.]+$`)
	infoKeyPattern = regexp.MustCompile(`^([A-Za-z_][0-9A-Za-z_.]*|1000G)$`)

	// ErrConflict 表示输出名本身合法，但有多个字段用了同一个名字。
	ErrConflict = errors.New("output INFO key conflicts")
	ErrInvalid  = errors.New("invalid annotation configuration")
)

type Config struct {
	Databases []Database
}

type Database struct {
	Path    string
	Prefix  string
	Fields  []string
	Aliases map[string]string
}

type SelectedField struct {
	Column    int    // 字段在库里的位置，从 0 开始。
	OutputKey string // 写进输出 VCF 的字段名。
}

// Load 读取配置文件。解析失败时，错误消息会带上文件名。
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	cfg, err := Parse(raw)
	if err != nil {
		return Config{}, fmt.Errorf("%w: %s: %v", ErrInvalid, path, err)
	}
	return cfg, nil
}

// Parse 检查配置内容。需要查看库字段才能判断的规则留给 Resolve。
func Parse(raw []byte) (Config, error) {
	if !utf8.Valid(raw) {
		return Config{}, fmt.Errorf("invalid UTF-8 in JSON")
	}
	var cfg Config
	// 读到 databases 后，按原来的顺序检查列表中的每个库。
	err := strictjson.Object(raw, []string{"databases"}, func(_ string, value json.RawMessage) error {
		var entries []json.RawMessage
		if err := json.Unmarshal(value, &entries); err != nil {
			return err
		}
		for i, entry := range entries {
			db, err := parseDatabase(entry)
			if err != nil {
				return fmt.Errorf("entry [%d]: %w", i, err)
			}
			cfg.Databases = append(cfg.Databases, db)
		}
		return nil
	})
	if err != nil {
		return Config{}, err
	}
	if len(cfg.Databases) == 0 {
		return Config{}, fmt.Errorf("databases must be a non-empty array")
	}
	return cfg, nil
}

// parseDatabase 读取一个库的配置，检查路径、前缀、字段列表和别名的写法。
func parseDatabase(raw json.RawMessage) (Database, error) {
	var db Database
	// 每读到一项，就按它的名字决定该怎样检查和保存。
	err := strictjson.Object(raw, []string{"path", "prefix", "fields", "aliases"}, func(key string, value json.RawMessage) error {
		switch key {
		case "path":
			return json.Unmarshal(value, &db.Path)
		case "prefix":
			if err := json.Unmarshal(value, &db.Prefix); err != nil {
				return err
			}
			if db.Prefix != "" && (!prefixPattern.MatchString(db.Prefix) || strings.HasPrefix(db.Prefix, "_") || strings.HasSuffix(db.Prefix, "_")) {
				return fmt.Errorf("invalid prefix %q", db.Prefix)
			}
		case "fields":
			// 用 *string 是为了区分没填值的 null 和空字符串。
			var names []*string
			if err := json.Unmarshal(value, &names); err != nil {
				return err
			}
			seen := make(map[string]bool, len(names))
			for i, name := range names {
				if name == nil || *name == "" {
					return fmt.Errorf("entry [%d]: expected a non-empty field name", i)
				}
				if seen[*name] {
					return fmt.Errorf("duplicate field %q", *name)
				}
				seen[*name] = true
				db.Fields = append(db.Fields, *name)
			}
		case "aliases":
			db.Aliases = make(map[string]string)
			// 每条别名都要有原字段名，新的字段名也必须能写进 VCF。
			return strictjson.Object(value, nil, func(source string, raw json.RawMessage) error {
				var target string
				if err := json.Unmarshal(raw, &target); err != nil {
					return err
				}
				if source == "" || !infoKeyPattern.MatchString(target) {
					return fmt.Errorf("invalid alias %q -> %q", source, target)
				}
				db.Aliases[source] = target
				return nil
			})
		}
		return nil
	})
	if err != nil {
		return Database{}, err
	}
	if db.Path == "" {
		return Database{}, fmt.Errorf("path must be a non-empty string")
	}
	return db, nil
}

// Resolve 按配置里的库顺序和字段顺序，找出每个字段在库里的位置和输出名。
// schemas 是各库的字段表，顺序要和 Databases 一致。
func (c Config) Resolve(schemas []immkv.Schema) ([][]SelectedField, error) {
	return c.ResolveWithHeader(schemas, nil)
}

// ResolveWithHeader 同时检查库与查询表头的名字冲突，一次报出全部冲突。
func (c Config) ResolveWithHeader(schemas []immkv.Schema, headerKeys map[string]bool) ([][]SelectedField, error) {
	if len(c.Databases) != len(schemas) {
		return nil, fmt.Errorf("database and schema counts differ")
	}
	selected := make([][]SelectedField, len(schemas))
	type source struct {
		database int
		field    string
	}
	sources := make(map[string][]source)
	for i, db := range c.Databases {
		fields, err := db.resolve(schemas[i])
		if err != nil {
			return nil, fmt.Errorf("%w: databases[%d] (%q): %v", ErrInvalid, i, db.Path, err)
		}
		selected[i] = fields
		for _, field := range fields {
			sources[field.OutputKey] = append(sources[field.OutputKey], source{i, schemas[i][field.Column].Name})
		}
	}
	// 先记下每个输出名来自哪些库和字段，再一次报出所有撞名。
	var conflicts []string
	for key, origins := range sources {
		if len(origins) < 2 && !headerKeys[key] {
			continue
		}
		var labels []string
		if headerKeys[key] {
			labels = append(labels, "query VCF header")
		}
		for _, origin := range origins {
			labels = append(labels, fmt.Sprintf("databases[%d] (%q) field %q", origin.database, c.Databases[origin.database].Path, origin.field))
		}
		conflicts = append(conflicts, fmt.Sprintf("%q: %s", key, strings.Join(labels, ", ")))
	}
	if len(conflicts) != 0 {
		slices.Sort(conflicts)
		return nil, fmt.Errorf("%w: %s", ErrConflict, strings.Join(conflicts, "; "))
	}
	return selected, nil
}

// resolve 根据一个库的字段表找到选中的字段，算出每个字段最终使用的名字。
func (db Database) resolve(schema immkv.Schema) ([]SelectedField, error) {
	cols, err := schema.Columns(db.Fields)
	if err != nil {
		return nil, fmt.Errorf("fields: %w", err)
	}
	if len(cols) == 0 {
		// 没有指定字段时，按库里的顺序全选。
		cols = make([]int, len(schema))
		for i := range cols {
			cols[i] = i
		}
	}
	selected := make([]SelectedField, 0, len(cols))
	usedAliases := 0
	for _, col := range cols {
		name := schema[col].Name
		key := name
		// 别名是完整的输出名，有别名就不再加前缀。
		if alias, ok := db.Aliases[name]; ok {
			key = alias
			usedAliases++
		} else if db.Prefix != "" {
			key = db.Prefix + "_" + name
		}
		if !infoKeyPattern.MatchString(key) {
			return nil, fmt.Errorf("field %q: invalid output INFO key %q", name, key)
		}
		selected = append(selected, SelectedField{Column: col, OutputKey: key})
	}
	if usedAliases != len(db.Aliases) {
		var unused []string
		for name := range db.Aliases {
			if col := schema.Index(name); !slices.Contains(cols, col) {
				unused = append(unused, name)
			}
		}
		slices.Sort(unused)
		return nil, fmt.Errorf("alias sources not selected: %q", unused)
	}
	return selected, nil
}
