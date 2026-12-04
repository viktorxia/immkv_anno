package meta

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/viktorxia/immkv"
	"github.com/viktorxia/immkv_anno/internal/strictjson"
)

const buildSourceFile = "immkv_anno.build.json"

// WriteBuildSource 用临时文件写好来源记录，再改成正式文件名。
func (lib *Library) WriteBuildSource(engine string) (err error) {
	f, err := os.CreateTemp(lib.Path, ".build-source-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(f.Name()))
		}
	}()
	m := lib.Shards[0]
	err = json.NewEncoder(f).Encode(struct {
		Version    int    `json:"version"`
		Engine     string `json:"engine_version"`
		BuildID    string `json:"build_id"`
		SchemaHash string `json:"schema_hash"`
	}{1, engine, m.BuildID, m.SchemaHash})
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(lib.Path, buildSourceFile))
}

type ProjectionStatus string

const (
	ProjectionVerified      ProjectionStatus = "verified"
	ProjectionUnverified    ProjectionStatus = "unverified"
	ProjectionNotApplicable ProjectionStatus = "not_applicable"
)

// readProjection 记录数值 R/G 字段的建库来源是否能确认，供选择字段时检查。
func (lib *Library) readProjection() {
	// 只有库里含数值 R/G 字段时，才需要核对它是怎么建出来的。
	lib.NumericRGProjection = ProjectionNotApplicable
	for _, field := range lib.Schema {
		if (field.Number == "R" || field.Number == "G") &&
			(field.Type == immkv.TypeInteger || field.Type == immkv.TypeFloat) {
			// 各分片的建库编号和字段表已核对过，用第一份清单比对即可。
			lib.projectionErr = verifyBuildSource(filepath.Join(lib.Path, buildSourceFile), lib.Shards[0])
			lib.NumericRGProjection = ProjectionVerified
			if lib.projectionErr != nil {
				lib.NumericRGProjection = ProjectionUnverified
			}
			return
		}
	}
}

// verifyBuildSource 检查建库记录的版本，并把建库编号和字段表编号与库清单比对。
func verifyBuildSource(path string, manifest *immkv.Manifest) error {
	exists, err := regularFile(path)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("missing %s", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var version int
	var engineVersion, buildID, schemaHash string
	// 读到一项就存下来，等文件读完后再逐项比对。
	err = strictjson.Object(raw, []string{"version", "engine_version", "build_id", "schema_hash"}, func(key string, value json.RawMessage) error {
		switch key {
		case "version":
			return json.Unmarshal(value, &version)
		case "engine_version":
			return json.Unmarshal(value, &engineVersion)
		case "build_id":
			return json.Unmarshal(value, &buildID)
		case "schema_hash":
			return json.Unmarshal(value, &schemaHash)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	switch {
	case version != 1:
		return fmt.Errorf("%s: expected source record version 1, got %d", path, version)
	case engineVersion != "v0.0.9":
		return fmt.Errorf("%s: unexpected engine_version %q", path, engineVersion)
	case buildID != manifest.BuildID:
		return fmt.Errorf("%s: build_id does not match manifest", path)
	case !strings.EqualFold(schemaHash, manifest.SchemaHash):
		return fmt.Errorf("%s: schema_hash does not match manifest", path)
	}
	return nil
}

// ValidateSelection 检查选中的字段能不能查。columns 为空时检查所有字段。
func (lib *Library) ValidateSelection(columns []int) error {
	if len(columns) == 0 {
		for i := range lib.Schema {
			if err := lib.validateField(lib.Schema[i]); err != nil {
				return err
			}
		}
		return nil
	}
	for _, col := range columns {
		if col < 0 || col >= len(lib.Schema) {
			return fmt.Errorf("library %q: column %d out of range", lib.Path, col)
		}
		if err := lib.validateField(lib.Schema[col]); err != nil {
			return err
		}
	}
	return nil
}

// validateField 检查单个 R/G 字段是否能查；其他字段不受这里的限制。
func (lib *Library) validateField(field immkv.Field) error {
	// 数值 R/G 在建库时会按当前 ALT 挑出对应的值，旧库不一定做过这一步。
	if field.Number != "R" && field.Number != "G" {
		return nil
	}
	if field.Type == immkv.TypeString {
		return fmt.Errorf("library %q: field %q (String, Number=%s) is not queryable; exclude it using fields", lib.Path, field.Name, field.Number)
	}
	if lib.projectionErr != nil {
		return fmt.Errorf("library %q: field %q (Number=%s) has unverified projection; rebuild from the source VCF with immkv_anno build: %w", lib.Path, field.Name, field.Number, lib.projectionErr)
	}
	return nil
}
