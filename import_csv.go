package main

import (
	"bufio"
	"database/sql"
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/lib/pq"
)

type controlFile struct {
	Name               string            `toml:"name"`
	TargetTable        string            `toml:"target_table"`
	StagingTablePrefix string            `toml:"staging_table_prefix"`
	MergeSQLFile       string            `toml:"merge_sql_file"`
	EnvFile            string            `toml:"env_file"`
	CsvFile            string            `toml:"csv_file"`
	SqlFile            string            `toml:"sql_file"`
	Env                map[string]string `toml:"env"`
	CopyColumns        []string          `toml:"copy_columns"`
}

type copyCol struct {
	Target string
	Kind   string
	Index  int
	Fixed  string
}

func runImport(controlPath string) int {
	data, err := os.ReadFile(controlPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: reading control file %s: %v\n", controlPath, err)
		return 1
	}

	var ctrl controlFile
	if _, err := toml.Decode(string(data), &ctrl); err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: parse control file: %v\n", err)
		return 1
	}

	if ctrl.EnvFile != "" {
		if err := loadEnvFile(ctrl.EnvFile); err != nil {
			fmt.Fprintf(os.Stderr, "psql-go: load env file: %v\n", err)
			return 1
		}
	}

	csvPath := os.Getenv("CSV_PATH")
	if csvPath == "" {
		fmt.Fprintln(os.Stderr, "psql-go: CSV_PATH environment variable is required for import")
		return 1
	}

	host := envOrDefault("PGHOST", "localhost")
	port := envOrDefault("PGPORT", "5432")
	dbname := os.Getenv("PGDATABASE")
	username := os.Getenv("PGUSER")
	if dbname == "" || username == "" {
		fmt.Fprintln(os.Stderr, "psql-go: PGDATABASE and PGUSER must be set for import")
		return 1
	}
	password := os.Getenv("PGPASSWORD")
	sslmode := envOrDefault("PGSSLMODE", "require")

	dsn := fmt.Sprintf("host=%s port=%s dbname=%s user=%s password=%s sslmode=%s",
		host, port, dbname, username, password, sslmode)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: connection error: %v\n", err)
		return 1
	}
	defer db.Close()

	bizDate := os.Getenv("BIZ_DATE")
	if bizDate == "" {
		bizDate = time.Now().Format("2006-01-02")
	}
	executionTime := time.Now().Format("20060102150405")
	stagingTable := ctrl.StagingTablePrefix
	if stagingTable == "" {
		stagingTable = "staging"
	}
	stagingTable = fmt.Sprintf("%s_%s", stagingTable, strings.ReplaceAll(bizDate, "-", ""))

	tx, err := db.Begin()
	if err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: begin tx: %v\n", err)
		return 1
	}

	if _, err := tx.Exec("SET statement_timeout = '30min'"); err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: set timeout: %v\n", err)
		tx.Rollback()
		return 1
	}

	createSQL := fmt.Sprintf("CREATE TEMP TABLE %s ON COMMIT DROP AS SELECT * FROM %s WHERE 1 = 0;",
		pqQuoteIdentifier(stagingTable), ctrl.TargetTable)
	if _, err := tx.Exec(createSQL); err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: create temp table: %v\n", err)
		tx.Rollback()
		return 1
	}

	colsDesc, err := parseCopyColumns(ctrl.CopyColumns)
	if err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: parse copy_columns: %v\n", err)
		tx.Rollback()
		return 1
	}
	if len(colsDesc) == 0 {
		fmt.Fprintln(os.Stderr, "psql-go: no copy_columns defined in control file")
		tx.Rollback()
		return 1
	}

	targetCols := make([]string, len(colsDesc))
	for i, d := range colsDesc {
		targetCols[i] = d.Target
	}

	f, err := os.Open(csvPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: open csv %s: %v\n", csvPath, err)
		tx.Rollback()
		return 1
	}
	defer f.Close()

	r := csv.NewReader(bufio.NewReader(f))
	r.FieldsPerRecord = -1

	stmt, err := tx.Prepare(pq.CopyIn(stagingTable, targetCols...))
	if err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: prepare copy: %v\n", err)
		tx.Rollback()
		return 1
	}

	firstRow, err := r.Read()
	if err == io.EOF {
		fmt.Fprintln(os.Stderr, "psql-go: csv is empty")
		stmt.Close()
		tx.Rollback()
		return 1
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: read csv header: %v\n", err)
		stmt.Close()
		tx.Rollback()
		return 1
	}
	stripBOM(firstRow)

	hasHeader := detectHeader(firstRow, colsDesc)
	if !hasHeader {
		if err := processCsvRowExec(stmt, firstRow, colsDesc); err != nil {
			fmt.Fprintf(os.Stderr, "psql-go: copy row: %v\n", err)
			stmt.Close()
			tx.Rollback()
			return 1
		}
	}

	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "psql-go: read csv row: %v\n", err)
			stmt.Close()
			tx.Rollback()
			return 1
		}
		if err := processCsvRowExec(stmt, row, colsDesc); err != nil {
			fmt.Fprintf(os.Stderr, "psql-go: copy row: %v\n", err)
			stmt.Close()
			tx.Rollback()
			return 1
		}
	}

	if _, err := stmt.Exec(); err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: finalize copy: %v\n", err)
		stmt.Close()
		tx.Rollback()
		return 1
	}
	if err := stmt.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: close copy stmt: %v\n", err)
		tx.Rollback()
		return 1
	}

	if ctrl.MergeSQLFile != "" {
		mergePath := ctrl.MergeSQLFile
		if !filepath.IsAbs(mergePath) {
			mergePath = filepath.Join(filepath.Dir(controlPath), mergePath)
		}
		mergeData, err := os.ReadFile(mergePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "psql-go: read merge sql: %v\n", err)
			tx.Rollback()
			return 1
		}
		merged := substituteVariables(string(mergeData), map[string]string{
			"target_table":         ctrl.TargetTable,
			"staging_table":        stagingTable,
			"staging_table_prefix": ctrl.StagingTablePrefix,
			"biz_date":             bizDate,
			"execution_time":       executionTime,
		})
		if _, err := tx.Exec(merged); err != nil {
			fmt.Fprintf(os.Stderr, "psql-go: execute merge sql: %v\n", err)
			tx.Rollback()
			return 1
		}
	}

	if err := tx.Commit(); err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: commit: %v\n", err)
		return 1
	}

	fmt.Fprintln(os.Stdout, "import completed")
	return 0
}

func loadEnvFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		k := strings.TrimSpace(parts[0])
		v := strings.TrimSpace(parts[1])
		if os.Getenv(k) == "" {
			os.Setenv(k, v)
		}
	}
	return scanner.Err()
}

func substituteVariables(s string, vars map[string]string) string {
	for k, v := range vars {
		s = strings.ReplaceAll(s, "${"+k+"}", v)
	}
	return s
}

func pqQuoteIdentifier(id string) string {
	parts := strings.Split(id, ".")
	for i, p := range parts {
		p = strings.ReplaceAll(p, "\"", "\"\"")
		parts[i] = "\"" + p + "\""
	}
	return strings.Join(parts, ".")
}

func parseCopyColumns(src []string) ([]copyCol, error) {
	var out []copyCol
	for _, s := range src {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		parts := strings.Split(s, ":")
		if len(parts) == 1 {
			out = append(out, copyCol{Target: parts[0], Kind: "default"})
			continue
		}
		target := parts[0]
		if len(parts) == 2 {
			if idx, err := strconv.Atoi(parts[1]); err == nil {
				out = append(out, copyCol{Target: target, Kind: "index", Index: idx})
				continue
			}
		}
		for i := 1; i < len(parts); i++ {
			if strings.ToLower(parts[i]) == "fixed" {
				val := ""
				if i-1 >= 1 {
					val = parts[i-1]
				}
				out = append(out, copyCol{Target: target, Kind: "fixed", Fixed: val})
				goto next
			}
		}
		out = append(out, copyCol{Target: target, Kind: "fixed", Fixed: strings.Join(parts[1:], ":")})
	next:
	}
	return out, nil
}

func detectHeader(firstRow []string, desc []copyCol) bool {
	if len(firstRow) == 0 {
		return false
	}
	csvCursor := 0
	totalDefaults := 0
	matches := 0
	for _, d := range desc {
		if d.Kind == "index" || d.Kind == "fixed" {
			continue
		}
		totalDefaults++
		if csvCursor >= len(firstRow) {
			break
		}
		if strings.EqualFold(strings.TrimSpace(firstRow[csvCursor]), strings.TrimSpace(d.Target)) {
			matches++
		}
		csvCursor++
	}
	if totalDefaults == 0 {
		return false
	}
	return matches*2 >= totalDefaults
}

func processCsvRowExec(stmt *sql.Stmt, row []string, desc []copyCol) error {
	vals := make([]any, len(desc))
	csvCursor := 0
	for i, d := range desc {
		switch d.Kind {
		case "fixed":
			vals[i] = d.Fixed
		case "index":
			idx := d.Index - 1
			if idx >= 0 && idx < len(row) {
				vals[i] = row[idx]
			} else {
				vals[i] = ""
			}
		default:
			if csvCursor < len(row) {
				vals[i] = row[csvCursor]
			} else {
				vals[i] = ""
			}
			csvCursor++
		}
	}
	_, err := stmt.Exec(vals...)
	return err
}

func stripBOM(row []string) {
	if len(row) == 0 {
		return
	}
	row[0] = strings.TrimPrefix(row[0], "\uFEFF")
}
