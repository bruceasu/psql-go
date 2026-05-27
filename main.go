package main

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"strings"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	var (
		command    string
		sqlFile    string
		tuplesOnly bool
		host       string
		port       string
		dbname     string
		username   string
		exportMode bool
		outputFile string
	)

	i := 0
	for i < len(args) {
		arg := args[i]
		switch {
		case arg == "--help" || arg == "-?":
			printHelp()
			return 0
		case arg == "-c" && i+1 < len(args):
			command = args[i+1]
			i += 2
		case arg == "-f" && i+1 < len(args):
			sqlFile = args[i+1]
			i += 2
		case arg == "-t":
			tuplesOnly = true
			i++
		case arg == "-export":
			exportMode = true
			i++
		case arg == "--output" && i+1 < len(args):
			outputFile = args[i+1]
			i += 2
		case arg == "-q", arg == "--no-psqlrc":
			i++
		case strings.HasPrefix(arg, "-v") && i+1 < len(args):
			i += 2
		case strings.HasPrefix(arg, "-v"):
			i++
		case (arg == "-h" || arg == "--host") && i+1 < len(args):
			host = args[i+1]
			i += 2
		case (arg == "-p" || arg == "--port") && i+1 < len(args):
			port = args[i+1]
			i += 2
		case (arg == "-d" || arg == "--dbname") && i+1 < len(args):
			dbname = args[i+1]
			i += 2
		case (arg == "-U" || arg == "--username") && i+1 < len(args):
			username = args[i+1]
			i += 2
		default:
			fmt.Fprintf(os.Stderr, "psql-go: unknown option: %s\n", arg)
			return 1
		}
	}

	for i := 0; i < len(args); i++ {
		if args[i] == "-import" && i+1 < len(args) {
			return runImport(args[i+1])
		}
	}

	if command != "" && sqlFile != "" {
		fmt.Fprintln(os.Stderr, "psql-go: -c and -f are mutually exclusive")
		return 1
	}
	if sqlFile != "" {
		var data []byte
		var err error
		if sqlFile == "-" {
			data, err = io.ReadAll(os.Stdin)
		} else {
			data, err = os.ReadFile(sqlFile)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "psql-go: reading %s: %v\n", sqlFile, err)
			return 1
		}
		command = strings.TrimSpace(string(data))
	}
	if command == "" {
		fmt.Fprintln(os.Stderr, "psql-go: -c <command> or -f <file> is required")
		return 1
	}

	if host == "" {
		host = envOrDefault("PGHOST", "localhost")
	}
	if port == "" {
		port = envOrDefault("PGPORT", "5432")
	}
	if dbname == "" {
		dbname = os.Getenv("PGDATABASE")
	}
	if username == "" {
		username = os.Getenv("PGUSER")
	}
	if dbname == "" {
		fmt.Fprintln(os.Stderr, "psql-go: database name required (PGDATABASE or -d)")
		return 1
	}
	if username == "" {
		fmt.Fprintln(os.Stderr, "psql-go: username required (PGUSER or -U)")
		return 1
	}

	password := os.Getenv("PGPASSWORD")
	if password == "" {
		password = lookupPgpass(host, port, dbname, username)
	}
	sslmode := envOrDefault("PGSSLMODE", "require")

	dsn := fmt.Sprintf("host=%s port=%s dbname=%s user=%s password=%s sslmode=%s",
		host, port, dbname, username, password, sslmode)

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: connection error: %v\n", err)
		return 1
	}
	defer db.Close()

	rows, err := db.Query(command)
	if err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: query error: %v\n", err)
		return 1
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: columns error: %v\n", err)
		return 1
	}

	var out io.Writer = os.Stdout
	if outputFile != "" {
		f, err := os.Create(outputFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "psql-go: create output file: %v\n", err)
			return 1
		}
		defer f.Close()
		out = f
	}

	values := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for j := range values {
		ptrs[j] = &values[j]
	}

	if exportMode {
		if err := runExportCSV(rows, cols, values, ptrs, out, tuplesOnly); err != nil {
			fmt.Fprintf(os.Stderr, "psql-go: %v\n", err)
			return 1
		}
	} else {
		if err := runTextOutput(rows, cols, values, ptrs, out, tuplesOnly); err != nil {
			fmt.Fprintf(os.Stderr, "psql-go: %v\n", err)
			return 1
		}
	}

	if err := rows.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "psql-go: rows error: %v\n", err)
		return 1
	}
	return 0
}

func printHelp() {
	help := `psql-go: lightweight psql replacement for ECS Fargate containers.

Usage:
  psql-go [OPTIONS]

Options:
  -c "SQL"              Execute a SQL command string
  -f <file>             Read SQL from file ("-" for stdin; mutually exclusive with -c)
  -t                    Tuples-only output (no column headers/footers)
  -export               Export results as CSV format
  --output <file>       Output results to specified file instead of terminal
  -import <control.toml> Run import by control file
  -q                    Quiet mode (accepted, no-op)
  -v KEY=VALUE          Set variable (accepted, always enabled)
  --no-psqlrc           Skip psqlrc (accepted, no-op)
  -h, --host HOST       Database server host (default: PGHOST or localhost)
  -p, --port PORT       Database server port (default: PGPORT or 5432)
  -d, --dbname DBNAME   Database name (default: PGDATABASE)
  -U, --username USER   Database user (default: PGUSER)
  --help, -?            Show this help message
`
	fmt.Print(help)
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
