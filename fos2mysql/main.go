// FOS2MySQL: คัดลอกทุกตารางจาก SQL Server (FOSDBX) ไปเก็บใน MySQL
// แล้ว (ถ้าต้องการ) รันสคริปต์ล้าง/ย่อไฟล์ Log ของ SQL Server ตามเดิม
package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	_ "github.com/microsoft/go-mssqldb"
)

type Config struct {
	SQLServer   string `json:"sqlserver_host"`
	SQLUser     string `json:"sqlserver_user"`
	SQLPass     string `json:"sqlserver_password"`
	SQLDB       string `json:"sqlserver_database"`
	SQLLogFile  string `json:"sqlserver_log_file"`
	MyHost      string `json:"mysql_host"`
	MyPort      string `json:"mysql_port"`
	MyUser      string `json:"mysql_user"`
	MyPass      string `json:"mysql_password"`
	MyDB        string `json:"mysql_database"`
	ShrinkAfter string `json:"shrink_log_after_copy"` // ask | yes | no
}

var (
	bgctx = context.Background()
	in    = bufio.NewReader(os.Stdin)
	out   io.Writer
)

func logf(format string, a ...any) {
	fmt.Fprintf(out, format+"\n", a...)
}

func ask(label, def string) string {
	if def != "" {
		fmt.Printf("%s [%s]: ", label, def)
	} else {
		fmt.Printf("%s: ", label)
	}
	s, _ := in.ReadString('\n')
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	return s
}

func pause() {
	fmt.Print("\nกด Enter เพื่อปิดหน้าต่าง...")
	in.ReadString('\n')
}

func exeDir() string {
	p, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(p)
}

func loadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Config{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("อ่าน %s ไม่ได้: %v", path, err)
	}
	return c, nil
}

func setupConfig(path string) *Config {
	fmt.Println("=== ตั้งค่าครั้งแรก (กด Enter เพื่อใช้ค่าในวงเล็บ) ===")
	c := &Config{}
	c.SQLServer = ask("SQL Server (เช่น localhost หรือ localhost\\SQLEXPRESS)", "localhost")
	c.SQLUser = ask("SQL Server user (เว้นว่าง = ใช้ Windows login)", "")
	if c.SQLUser != "" {
		c.SQLPass = ask("SQL Server password", "")
	}
	c.SQLDB = ask("ชื่อฐานข้อมูล SQL Server", "FOSDBX")
	c.SQLLogFile = ask("ชื่อไฟล์ Log ที่จะย่อ", "FOSDB_log")
	c.MyHost = ask("MySQL host", "203.154.63.211")
	c.MyPort = ask("MySQL port", "3306")
	c.MyUser = ask("MySQL user", "root")
	c.MyPass = ask("MySQL password", "")
	c.MyDB = ask("ชื่อฐานข้อมูลใน MySQL ที่จะเก็บ (สร้างให้อัตโนมัติ)", "fosdbx_backup")
	c.ShrinkAfter = "ask"
	b, _ := json.MarshalIndent(c, "", "  ")
	if err := os.WriteFile(path, b, 0600); err == nil {
		fmt.Printf("บันทึกการตั้งค่าไว้ที่ %s (แก้ไขได้ภายหลัง)\n\n", path)
	}
	return c
}

func mssqlDSN(c *Config) string {
	q := url.Values{}
	q.Set("database", c.SQLDB)
	q.Set("encrypt", "disable")
	q.Set("app name", "FOS2MySQL")
	host := c.SQLServer
	inst := ""
	if i := strings.Index(host, "\\"); i >= 0 {
		inst = host[i+1:]
		host = host[:i]
	}
	port := ""
	if i := strings.LastIndex(host, ","); i >= 0 { // localhost,1433
		port = host[i+1:]
		host = host[:i]
	}
	if host == "." || host == "(local)" {
		host = "localhost"
	}
	u := &url.URL{Scheme: "sqlserver", Host: host, RawQuery: q.Encode()}
	if port != "" {
		u.Host = host + ":" + port
	}
	if inst != "" {
		u.Path = inst
	}
	if c.SQLUser != "" {
		u.User = url.UserPassword(c.SQLUser, c.SQLPass)
	} else {
		q.Set("integrated security", "SSPI")
		u.RawQuery = q.Encode()
	}
	return u.String()
}

func mysqlDSN(c *Config, db string) string {
	m := mysql.NewConfig()
	m.User = c.MyUser
	m.Passwd = c.MyPass
	m.Net = "tcp"
	m.Addr = c.MyHost + ":" + c.MyPort
	m.DBName = db
	m.Params = map[string]string{"charset": "utf8mb4"}
	m.Collation = "utf8mb4_unicode_ci"
	m.Timeout = 15 * time.Second
	m.ReadTimeout = 10 * time.Minute
	m.WriteTimeout = 10 * time.Minute
	m.AllowNativePasswords = true
	m.MaxAllowedPacket = 0 // ใช้ค่าจากเซิร์ฟเวอร์
	return m.FormatDSN()
}

type column struct {
	Name      string
	Type      string
	MaxLen    int // characters; -1 = max
	Precision int
	Scale     int
	Nullable  bool
}

type table struct {
	Schema, Name string
	Cols         []column
}

func (t table) mysqlName() string {
	if strings.EqualFold(t.Schema, "dbo") {
		return t.Name
	}
	return t.Schema + "_" + t.Name
}

func qMS(s string) string { return "[" + strings.ReplaceAll(s, "]", "]]") + "]" }
func qMy(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }

// แปลงชนิดข้อมูล SQL Server -> MySQL; คืนค่า (ชนิด MySQL, นิพจน์ SELECT ฝั่ง SQL Server)
func mapType(c column, wide bool) (string, string) {
	sel := qMS(c.Name)
	t := strings.ToLower(c.Type)
	switch t {
	case "bigint":
		return "BIGINT", sel
	case "int":
		return "INT", sel
	case "smallint":
		return "SMALLINT", sel
	case "tinyint":
		return "TINYINT UNSIGNED", sel
	case "bit":
		return "TINYINT(1)", sel
	case "decimal", "numeric":
		p, s := c.Precision, c.Scale
		if p <= 0 || p > 65 {
			p = 38
		}
		if s > 30 {
			s = 30
		}
		return fmt.Sprintf("DECIMAL(%d,%d)", p, s), sel
	case "money":
		return "DECIMAL(19,4)", sel
	case "smallmoney":
		return "DECIMAL(10,4)", sel
	case "float":
		return "DOUBLE", sel
	case "real":
		return "FLOAT", sel
	case "date":
		return "DATE", sel
	case "datetime", "smalldatetime":
		return "DATETIME(3)", sel
	case "datetime2":
		return "DATETIME(6)", sel
	case "time":
		return "TIME(6)", sel
	case "datetimeoffset":
		return "VARCHAR(40)", "CONVERT(varchar(40)," + sel + ",127)"
	case "uniqueidentifier":
		return "CHAR(36)", "CONVERT(char(36)," + sel + ")"
	case "char", "nchar", "varchar", "nvarchar":
		if c.MaxLen == -1 {
			return "LONGTEXT", sel
		}
		if wide || c.MaxLen > 255 {
			return "TEXT", sel
		}
		n := c.MaxLen
		if n < 1 {
			n = 1
		}
		return fmt.Sprintf("VARCHAR(%d)", n), sel
	case "text", "ntext":
		return "LONGTEXT", sel
	case "xml", "sql_variant":
		return "LONGTEXT", "CONVERT(nvarchar(max)," + sel + ")"
	case "hierarchyid", "geography", "geometry":
		return "LONGTEXT", sel + ".ToString()"
	case "binary", "varbinary", "image":
		return "LONGBLOB", sel
	case "timestamp", "rowversion":
		return "BINARY(8)", sel
	default:
		return "LONGTEXT", "CONVERT(nvarchar(max)," + sel + ")"
	}
}

func listTables(db *sql.DB) ([]table, error) {
	rows, err := db.Query(`
SELECT c.TABLE_SCHEMA, c.TABLE_NAME, c.COLUMN_NAME, c.DATA_TYPE,
       ISNULL(c.CHARACTER_MAXIMUM_LENGTH,0), ISNULL(c.NUMERIC_PRECISION,0), ISNULL(c.NUMERIC_SCALE,0),
       CASE WHEN c.IS_NULLABLE='YES' THEN 1 ELSE 0 END
FROM INFORMATION_SCHEMA.COLUMNS c
JOIN INFORMATION_SCHEMA.TABLES t ON t.TABLE_SCHEMA=c.TABLE_SCHEMA AND t.TABLE_NAME=c.TABLE_NAME
WHERE t.TABLE_TYPE='BASE TABLE' AND t.TABLE_NAME NOT IN ('sysdiagrams')
ORDER BY c.TABLE_SCHEMA, c.TABLE_NAME, c.ORDINAL_POSITION`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []table
	idx := map[string]int{}
	for rows.Next() {
		var s, tn string
		var c column
		var maxLen, prec, scale int64
		var nullable int
		if err := rows.Scan(&s, &tn, &c.Name, &c.Type, &maxLen, &prec, &scale, &nullable); err != nil {
			return nil, err
		}
		c.MaxLen, c.Precision, c.Scale, c.Nullable = int(maxLen), int(prec), int(scale), nullable == 1
		k := s + "." + tn
		i, ok := idx[k]
		if !ok {
			list = append(list, table{Schema: s, Name: tn})
			i = len(list) - 1
			idx[k] = i
		}
		list[i].Cols = append(list[i].Cols, c)
	}
	return list, rows.Err()
}

func buildDDL(t table) (string, []string) {
	// ถ้าคอลัมน์ VARCHAR รวมกันยาวเกินขีดจำกัดแถวของ MySQL ให้ใช้ TEXT แทน
	total := 0
	for _, c := range t.Cols {
		ty, _ := mapType(c, false)
		if strings.HasPrefix(ty, "VARCHAR") {
			total += c.MaxLen*4 + 2
		} else {
			total += 16
		}
	}
	wide := total > 60000
	var defs, sels []string
	for _, c := range t.Cols {
		ty, sel := mapType(c, wide)
		null := " NULL"
		if !c.Nullable {
			null = " NOT NULL"
		}
		defs = append(defs, "  "+qMy(c.Name)+" "+ty+null)
		sels = append(sels, sel)
	}
	ddl := "CREATE TABLE " + qMy(t.mysqlName()) + " (\n" + strings.Join(defs, ",\n") +
		"\n) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci"
	return ddl, sels
}

func copyTable(ms, my *sql.DB, t table) (int64, error) {
	ddl, sels := buildDDL(t)
	name := qMy(t.mysqlName())
	if _, err := my.Exec("DROP TABLE IF EXISTS " + name); err != nil {
		return 0, err
	}
	if _, err := my.Exec(ddl); err != nil {
		return 0, fmt.Errorf("สร้างตารางไม่ได้: %v", err)
	}

	rows, err := ms.Query("SELECT " + strings.Join(sels, ", ") + " FROM " + qMS(t.Schema) + "." + qMS(t.Name) + " WITH (NOLOCK)")
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	nc := len(t.Cols)
	batch := 500
	if nc*batch > 60000 {
		batch = 60000 / nc
	}
	var colNames []string
	for _, c := range t.Cols {
		colNames = append(colNames, qMy(c.Name))
	}
	ph := "(" + strings.TrimSuffix(strings.Repeat("?,", nc), ",") + ")"
	prefix := "INSERT INTO " + name + " (" + strings.Join(colNames, ",") + ") VALUES "

	conn, err := my.Conn(bgctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	conn.ExecContext(bgctx, "SET SESSION sql_mode='NO_ENGINE_SUBSTITUTION'")
	conn.ExecContext(bgctx, "SET SESSION foreign_key_checks=0")

	var count int64
	vals := make([]any, 0, batch*nc)
	n := 0
	tx, err := conn.BeginTx(bgctx, nil)
	if err != nil {
		return 0, err
	}
	scan := make([]any, nc)
	ptrs := make([]any, nc)
	for i := range scan {
		ptrs[i] = &scan[i]
	}
	last := time.Now()
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			tx.Rollback()
			return count, err
		}
		for _, v := range scan {
			if b, ok := v.([]byte); ok { // คัดลอกเพราะ buffer ถูกใช้ซ้ำ
				v = append([]byte(nil), b...)
			}
			vals = append(vals, v)
		}
		n++
		if n >= batch {
			if err := flushTx(tx, prefix, ph, &vals, &n, &count); err != nil {
				tx.Rollback()
				return count, err
			}
			if time.Since(last) > 3*time.Second {
				fmt.Printf("\r    ... %d แถว", count)
				last = time.Now()
			}
		}
	}
	if err := rows.Err(); err != nil {
		tx.Rollback()
		return count, err
	}
	if err := flushTx(tx, prefix, ph, &vals, &n, &count); err != nil {
		tx.Rollback()
		return count, err
	}
	return count, tx.Commit()
}

func flushTx(tx *sql.Tx, prefix, ph string, vals *[]any, n *int, count *int64) error {
	if *n == 0 {
		return nil
	}
	q := prefix + strings.TrimSuffix(strings.Repeat(ph+",", *n), ",")
	if _, err := tx.ExecContext(bgctx, q, (*vals)...); err != nil {
		return err
	}
	*count += int64(*n)
	*vals = (*vals)[:0]
	*n = 0
	return nil
}

func shrinkLog(ms *sql.DB, c *Config) error {
	db := qMS(c.SQLDB)
	steps := []string{
		"USE " + db,
		"ALTER DATABASE " + db + " SET RECOVERY SIMPLE",
		"DBCC SHRINKFILE (" + qMS(c.SQLLogFile) + ", 1)",
		"ALTER DATABASE " + db + " SET RECOVERY FULL",
	}
	conn, err := ms.Conn(bgctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	for _, s := range steps {
		logf("  > %s", s)
		if _, err := conn.ExecContext(bgctx, s); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	auto := false
	for _, a := range os.Args[1:] {
		a = strings.ToLower(strings.TrimLeft(a, "-/"))
		if a == "auto" {
			auto = true
		}
	}
	dir := exeDir()
	logPath := filepath.Join(dir, "fos2mysql_"+time.Now().Format("20060102_150405")+".log")
	lf, err := os.Create(logPath)
	if err == nil {
		defer lf.Close()
		out = io.MultiWriter(os.Stdout, lf)
	} else {
		out = os.Stdout
	}
	ok := run(dir, auto)
	logf("\nบันทึกผลไว้ที่ %s", logPath)
	if !auto {
		pause()
	}
	if !ok {
		os.Exit(1)
	}
}

func run(dir string, auto bool) bool {
	cfgPath := filepath.Join(dir, "config.json")
	c, err := loadConfig(cfgPath)
	if err != nil {
		if auto {
			logf("ไม่พบ config.json กรุณาเปิดโปรแกรมแบบปกติครั้งแรกเพื่อตั้งค่า")
			return false
		}
		c = setupConfig(cfgPath)
	}
	start := time.Now()
	logf("=== FOS2MySQL  %s ===", start.Format("2006-01-02 15:04:05"))
	logf("ต้นทาง : SQL Server %s / %s", c.SQLServer, c.SQLDB)
	logf("ปลายทาง: MySQL %s:%s / %s", c.MyHost, c.MyPort, c.MyDB)

	ms, err := sql.Open("sqlserver", mssqlDSN(c))
	if err == nil {
		err = ms.Ping()
	}
	if err != nil {
		logf("\n[ผิดพลาด] เชื่อมต่อ SQL Server ไม่ได้: %v", err)
		return false
	}
	defer ms.Close()

	root, err := sql.Open("mysql", mysqlDSN(c, ""))
	if err == nil {
		err = root.Ping()
	}
	if err != nil {
		logf("\n[ผิดพลาด] เชื่อมต่อ MySQL ไม่ได้: %v", err)
		logf("ตรวจสอบว่า MySQL เปิดพอร์ต %s ให้เครื่องนี้ และ user มีสิทธิ์เข้าจากภายนอก", c.MyPort)
		return false
	}
	_, err = root.Exec("CREATE DATABASE IF NOT EXISTS " + qMy(c.MyDB) + " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci")
	root.Close()
	if err != nil {
		logf("\n[ผิดพลาด] สร้างฐานข้อมูล %s ใน MySQL ไม่ได้: %v", c.MyDB, err)
		return false
	}
	my, err := sql.Open("mysql", mysqlDSN(c, c.MyDB))
	if err != nil {
		logf("\n[ผิดพลาด] %v", err)
		return false
	}
	defer my.Close()
	my.SetMaxOpenConns(2)

	tables, err := listTables(ms)
	if err != nil {
		logf("\n[ผิดพลาด] อ่านรายชื่อตารางไม่ได้: %v", err)
		return false
	}
	logf("พบ %d ตาราง\n", len(tables))

	var failed []string
	var total int64
	for i, t := range tables {
		ts := time.Now()
		logf("[%d/%d] %s.%s", i+1, len(tables), t.Schema, t.Name)
		n, err := copyTable(ms, my, t)
		fmt.Print("\r")
		if err != nil {
			logf("    ✗ ล้มเหลว: %v", err)
			failed = append(failed, t.Schema+"."+t.Name)
			continue
		}
		total += n
		logf("    ✓ %d แถว (%.1f วิ)", n, time.Since(ts).Seconds())
	}
	logf("\nคัดลอกเสร็จ %d/%d ตาราง รวม %d แถว ใช้เวลา %s",
		len(tables)-len(failed), len(tables), total, time.Since(start).Round(time.Second))

	if len(failed) > 0 {
		logf("ตารางที่คัดลอกไม่สำเร็จ: %s", strings.Join(failed, ", "))
		logf("ข้ามขั้นตอนล้าง Log เพราะคัดลอกไม่ครบ")
		return false
	}

	doShrink := strings.ToLower(c.ShrinkAfter)
	if doShrink == "" || doShrink == "ask" {
		if auto {
			doShrink = "no"
		} else {
			a := strings.ToLower(ask("\nคัดลอกครบแล้ว ต้องการรันสคริปต์ล้าง/ย่อไฟล์ Log ต่อเลยไหม? (y/n)", "n"))
			if a == "y" || a == "yes" {
				doShrink = "yes"
			}
		}
	}
	if doShrink == "yes" || doShrink == "y" {
		logf("\nกำลังล้างและย่อไฟล์ Log ...")
		if err := shrinkLog(ms, c); err != nil {
			logf("[ผิดพลาด] ล้าง Log ไม่สำเร็จ: %v", err)
			return false
		}
		logf("✓ ล้างและย่อไฟล์ Log เรียบร้อย")
	} else {
		logf("\nไม่ได้รันขั้นตอนล้าง Log")
	}
	return true
}
