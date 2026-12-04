package cmd

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"github.com/viktorxia/immkv"
	"github.com/viktorxia/immkv_anno/internal/anno"
	"github.com/viktorxia/immkv_anno/internal/config"
	"github.com/viktorxia/immkv_anno/internal/meta"
)

type shardInfo struct {
	Chrom           string `json:"chrom"`
	Records         uint64 `json:"records"`
	KeysBytes       int64  `json:"keys_bytes"`
	ValsBytes       int64  `json:"vals_bytes"`
	ColBytes        int64  `json:"col_bytes"`
	NonFiniteFloats int64  `json:"non_finite_floats"`
}

type fieldInfo struct {
	Column int    `json:"column"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Number string `json:"number"`
}

type libraryInfo struct {
	Library             string                `json:"library"`
	Format              string                `json:"format"`
	Version             int                   `json:"version"`
	BuildID             string                `json:"build_id"`
	SchemaHash          string                `json:"schema_hash"`
	BinWidth            uint32                `json:"bin_width"`
	TotalRecords        uint64                `json:"total_records"`
	TotalKeysBytes      int64                 `json:"total_keys_bytes"`
	TotalValsBytes      int64                 `json:"total_vals_bytes"`
	TotalColBytes       int64                 `json:"total_col_bytes"`
	FieldCounts         map[string]int        `json:"field_counts"`
	NumericRGProjection meta.ProjectionStatus `json:"numeric_rg_projection"`
	Shards              []shardInfo           `json:"shards"`
	Fields              []fieldInfo           `json:"fields"`
}

// runInfo 核对库并显示分片和字段清单。
func runInfo(cmd *cobra.Command, args []string) error {
	if len(args) != 1 || args[0] == "-" || args[0] == "" {
		return argumentError(fmt.Errorf("expected one library directory"))
	}
	lib, stream, err := meta.Open(args[0], immkv.StreamOptions{})
	if err != nil {
		return err
	}
	if err := stream.Close(); err != nil {
		return err
	}
	info := summarizeLibrary(lib)
	asJSON, _ := cmd.Flags().GetBool("json")
	if asJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(info)
	}
	return info.writeText(cmd.OutOrStdout())
}

// summarizeLibrary 逐个分片累计记录数、大小，再按字段类型计数。
func summarizeLibrary(lib *meta.Library) libraryInfo {
	m := lib.Shards[0]
	info := libraryInfo{
		Library: lib.Path, Format: m.Format, Version: m.Version, BuildID: m.BuildID,
		SchemaHash: m.SchemaHash, BinWidth: m.BinWidth, NumericRGProjection: lib.NumericRGProjection,
		FieldCounts: map[string]int{"Integer": 0, "Float": 0, "String": 0, "Flag": 0},
		Fields:      make([]fieldInfo, 0, len(lib.Schema)),
	}
	for _, m := range lib.Shards {
		info.Shards = append(info.Shards, shardInfo{m.Base, m.RecordCount, m.KeysBytes, m.ValsBytes, m.ColBytes, m.NonFiniteFloats})
		info.TotalRecords += m.RecordCount
		info.TotalKeysBytes += m.KeysBytes
		info.TotalValsBytes += m.ValsBytes
		info.TotalColBytes += m.ColBytes
	}
	for col, field := range lib.Schema {
		typ := field.Type.String()
		info.Fields = append(info.Fields, fieldInfo{col, field.Name, typ, field.Number})
		info.FieldCounts[typ]++
	}
	return info
}

// writeText 先写概览和分片合计，再列出字段和查询限制。
func (i libraryInfo) writeText(w io.Writer) error {
	if _, err := fmt.Fprintf(w, "library\t%s\nformat\t%s\nversion\t%d\nbuild_id\t%s\nschema_hash\t%s\nbin_width\t%d\nnumeric_rg_projection\t%s\nfields\tInteger=%d Float=%d String=%d Flag=%d\n\nchrom\trecords\tkeys_bytes\tvals_bytes\tcol_bytes\tnon_finite_floats\n", i.Library, i.Format, i.Version, i.BuildID, i.SchemaHash, i.BinWidth, i.NumericRGProjection, i.FieldCounts["Integer"], i.FieldCounts["Float"], i.FieldCounts["String"], i.FieldCounts["Flag"]); err != nil {
		return err
	}
	var nonFinite int64
	for _, s := range i.Shards {
		nonFinite += s.NonFiniteFloats
		if _, err := fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\n", s.Chrom, s.Records, s.KeysBytes, s.ValsBytes, s.ColBytes, s.NonFiniteFloats); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w, "total\t%d\t%d\t%d\t%d\t%d\n\ncolumn\tname\ttype\tnumber\tquery_limit\n", i.TotalRecords, i.TotalKeysBytes, i.TotalValsBytes, i.TotalColBytes, nonFinite); err != nil {
		return err
	}
	for _, f := range i.Fields {
		limit := "-"
		if f.Number == "R" || f.Number == "G" {
			if f.Type == "String" {
				limit = "exclude using fields"
			} else if i.NumericRGProjection == meta.ProjectionUnverified {
				limit = "rebuild or exclude using fields"
			}
		}
		if _, err := fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\n", f.Column, f.Name, f.Type, f.Number, limit); err != nil {
			return err
		}
	}
	return nil
}

// runGet 检查查询参数，按配置查库并报告是否命中。
func runGet(cmd *cobra.Command, args []string) error {
	if len(args) != 0 {
		return argumentError(fmt.Errorf("get does not take positional arguments"))
	}
	path, err := required(cmd, "c")
	if err != nil {
		return err
	}
	text, err := required(cmd, "q")
	if err != nil {
		return err
	}
	q, err := anno.ParseQuery(text)
	if err != nil {
		return argumentError(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	libs, err := anno.Select(cfg, nil)
	if err != nil {
		return err
	}
	asJSON, _ := cmd.Flags().GetBool("json")
	found, err := anno.Get(cmd.OutOrStdout(), libs, q, asJSON)
	if err == nil && !found {
		fmt.Fprintln(cmd.ErrOrStderr(), "no hit")
	}
	return err
}
