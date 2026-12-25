package internal

import (
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strings"
)

// DbIndex db index
type DbIndex struct {
	IndexType indexType
	Name      string
	SQL       string

	// 相关联的表
	RelationTables []string
}

type indexType string

const (
	indexTypePrimary    indexType = "PRIMARY"
	indexTypeIndex      indexType = "INDEX"
	indexTypeForeignKey indexType = "FOREIGN KEY"
	checkConstraint     indexType = "CHECK"
)

func (idx *DbIndex) alterAddSQL(drop bool) []string {
	var alterSQL []string
	if drop {
		dropSQL := idx.alterDropSQL()
		if len(dropSQL) != 0 {
			alterSQL = append(alterSQL, dropSQL)
		}
	}

	switch idx.IndexType {
	case indexTypePrimary:
		alterSQL = append(alterSQL, "ADD "+idx.SQL)
	case indexTypeIndex, indexTypeForeignKey:
		alterSQL = append(alterSQL, fmt.Sprintf("ADD %s", idx.SQL))
	case checkConstraint:
		alterSQL = append(alterSQL, fmt.Sprintf("ADD %s", idx.SQL))
	default:
		log.Fatalln("unknown indexType", idx.IndexType)
	}
	return alterSQL
}

func (idx *DbIndex) String() string {
	bs, _ := json.MarshalIndent(idx, "  ", " ")
	return string(bs)
}

func (idx *DbIndex) alterDropSQL() string {
	switch idx.IndexType {
	case indexTypePrimary:
		return "DROP PRIMARY KEY"
	case indexTypeIndex:
		return fmt.Sprintf("DROP INDEX `%s`", idx.Name)
	case indexTypeForeignKey:
		return fmt.Sprintf("DROP FOREIGN KEY `%s`", idx.Name)
	case checkConstraint:
		return fmt.Sprintf("DROP CHECK `%s`", idx.Name)
	default:
		log.Fatalln("unknown indexType", idx.IndexType)
	}
	return ""
}

func (idx *DbIndex) addRelationTable(table string) {
	table = strings.TrimSpace(table)
	if len(table) != 0 {
		idx.RelationTables = append(idx.RelationTables, table)
	}
}

// 匹配索引字段
var indexReg = regexp.MustCompile(`^([A-Z]+\s)?KEY\s`)

// 匹配外键
var foreignKeyReg = regexp.MustCompile("^CONSTRAINT `(.+)` FOREIGN KEY.+ REFERENCES `(.+)` ")

// Check约束
var checkConstraintReg = regexp.MustCompile("^CONSTRAINT `([^`]+)` CHECK \\(\\((.+)\\)\\)")

// InnoDB 仅支持 BTREE 索引，USING BTREE 是默认值，显式与否不影响存储结构与查询行为；
// 但 SHOW CREATE TABLE 会回显建索引时是否显式书写，不同环境的历史 SQL 习惯会造成
// 大量文本假差异（每处生成一对无意义的 DROP INDEX + ADD KEY），这里统一剥掉。
// 注意不剥 USING HASH：MEMORY 表的 HASH 索引与 BTREE 行为不同，属于真实差异。
var usingBtreeReg = regexp.MustCompile(`(?i)\s+USING\s+BTREE`)

func normalizeUsingBtree(line string) string {
	return usingBtreeReg.ReplaceAllString(line, "")
}

func parseDbIndexLine(line string) *DbIndex {
	line = strings.TrimSpace(line)
	line = normalizeUsingBtree(line)
	idx := &DbIndex{
		SQL:            line,
		RelationTables: []string{},
	}
	if strings.HasPrefix(line, "PRIMARY") {
		idx.IndexType = indexTypePrimary
		idx.Name = "PRIMARY KEY"
		return idx
	}

	// UNIQUE KEY `idx_a` (`a`) USING HASH COMMENT '注释',
	// FULLTEXT KEY `c` (`c`)
	// PRIMARY KEY (`d`)
	// KEY `idx_e` (`e`),
	if indexReg.MatchString(line) {
		arr := strings.Split(line, "`")
		idx.IndexType = indexTypeIndex
		if len(arr) >= 2 {
			idx.Name = arr[1]
			return idx
		}
		// Fallback for unquoted index names such as `KEY idx_e (e)`
		if fields := strings.Fields(line); len(fields) >= 2 {
			for i := 0; i < len(fields)-1; i++ {
				if strings.EqualFold(fields[i], "KEY") {
					idx.Name = strings.Trim(fields[i+1], "`\"(")
					return idx
				}
			}
		}
		return idx
	}

	// CONSTRAINT `busi_table_ibfk_1` FOREIGN KEY (`repo_id`) REFERENCES `repo_table` (`repo_id`)
	foreignMatches := foreignKeyReg.FindStringSubmatch(line)
	if len(foreignMatches) > 0 {
		idx.IndexType = indexTypeForeignKey
		idx.Name = foreignMatches[1]
		idx.addRelationTable(foreignMatches[2])
		return idx
	}

	// CONSTRAINT `chk_xx_1` CHECK ((`x` >= 0 and `y` <= 100))
	checkMatches := checkConstraintReg.FindStringSubmatch(line)
	if len(checkMatches) > 0 {
		idx.IndexType = checkConstraint
		idx.Name = checkMatches[1]
		return idx
	}

	log.Fatalln("db_index parse failed, unsupported, line:", line)
	return nil
}
