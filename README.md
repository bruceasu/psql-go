# psql-go

轻量级 `psql` 替代工具，面向容器环境（如 ECS Fargate）的 PostgreSQL 查询与 CSV 导入导出场景。

## 模块划分

- `main.go`：参数解析、连接初始化、流程调度。
- `export_csv.go`：查询结果导出（CSV / 文本）。
- `import_csv.go`：控制文件驱动的 CSV 导入与 merge 执行。
- `pgpass.go`：`PGPASSFILE` / 默认 `pgpass` 密码解析。

## 支持参数

- `-c "SQL"`：执行 SQL 字符串。
- `-f <file>`：从文件读取 SQL（`-` 表示 stdin）。
- `-t`：仅输出数据行（无列名）。
- `-export`：CSV 导出模式。
- `--output <file>`：输出到文件。
- `-import <control.toml>`：按控制文件执行 CSV 导入。
- `-h/-p/-d/-U`：覆盖 `PGHOST/PGPORT/PGDATABASE/PGUSER`。
- `-q`、`-v`、`--no-psqlrc`：兼容参数（保留但无额外行为）。

## CSV 处理说明

- 导出使用 Go 标准库 `encoding/csv.Writer`，符合 RFC 4180 常见转义行为。
- 导入使用 Go 标准库 `encoding/csv.Reader`，支持可变列宽（`FieldsPerRecord = -1`）。
- 导入首行会进行 BOM 去除与表头识别（按 `copy_columns` 默认列名匹配）。

## 环境变量

- `PGHOST`、`PGPORT`、`PGDATABASE`、`PGUSER`、`PGPASSWORD`、`PGSSLMODE`
- `PGPASSFILE`（可选）
- `CSV_PATH`（导入模式必需）
- `BIZ_DATE`（导入模式可选）

## 编译

```bash
# Windows
build.bat

# PowerShell
.\build.ps1
```
