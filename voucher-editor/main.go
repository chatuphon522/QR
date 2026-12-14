// VoucherEditor: โปรแกรมแก้ไขข้อมูล eVoucher (สถานะ/วันหมดอายุ ฯลฯ) แบบไฟล์เดียว
// ดับเบิลคลิก VoucherEditor.exe แล้วเบราว์เซอร์จะเปิดหน้าโปรแกรมให้เอง
//
// หลักความปลอดภัย:
//   - ทุกการแก้ไขต้อง preview ก่อน และส่งจำนวนแถวที่คาดไว้มาด้วย ถ้าจำนวนไม่ตรงจะ rollback
//   - transaction สั้น ๆ ปิดเสมอ (commit หรือ rollback) และตั้ง LOCK_TIMEOUT ไว้ ไม่ค้างล็อกตาราง
//   - บันทึกค่าเก่า/ใหม่ทุกแถวลงไฟล์ log ก่อน commit เพื่อใช้ undo
package main

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	_ "github.com/microsoft/go-mssqldb"
)

//go:embed web
var webFiles embed.FS

// ---------- การเชื่อมต่อ ----------

type ConnConfig struct {
	Server   string `json:"server"`
	Database string `json:"database"`
	Auth     string `json:"auth"` // "windows" หรือ "sql"
	User     string `json:"user"`
	Password string `json:"password,omitempty"`
}

var (
	mu      sync.Mutex
	db      *sql.DB
	curConn ConnConfig
)

func appDir() string {
	if d := os.Getenv("VOUCHER_EDITOR_DIR"); d != "" {
		return d
	}
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}

func settingsPath() string { return filepath.Join(appDir(), "VoucherEditor.json") }
func logDir() string       { return filepath.Join(appDir(), "VoucherEditor-logs") }

func quoteVal(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func (c ConnConfig) dsn() string {
	parts := []string{
		"server=" + quoteVal(c.Server),
		"database=" + quoteVal(c.Database),
		"TrustServerCertificate=true",
		"app name=VoucherEditor",
		"dial timeout=10",
	}
	if c.Auth == "sql" {
		parts = append(parts, "user id="+quoteVal(c.User), "password="+quoteVal(c.Password))
	} // ไม่ใส่ user id = ใช้ Windows authentication ของผู้ที่เปิดโปรแกรม
	return strings.Join(parts, ";")
}

func connect(c ConnConfig) error {
	if strings.TrimSpace(c.Server) == "" || strings.TrimSpace(c.Database) == "" {
		return errors.New("กรุณาใส่ชื่อ Server และ Database")
	}
	nd, err := sql.Open("sqlserver", c.dsn())
	if err != nil {
		return err
	}
	nd.SetMaxOpenConns(4)
	nd.SetConnMaxIdleTime(2 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var n int
	if err := nd.QueryRowContext(ctx, "SELECT COUNT(*) FROM sys.tables WHERE name IN ('Voucher','Promotion')").Scan(&n); err != nil {
		nd.Close()
		return err
	}
	if n != 2 {
		nd.Close()
		return fmt.Errorf("ฐานข้อมูล %s ไม่มีตาราง Voucher/Promotion", c.Database)
	}
	mu.Lock()
	if db != nil {
		db.Close()
	}
	db, curConn = nd, c
	mu.Unlock()
	saved := c
	saved.Password = ""
	if b, err := json.MarshalIndent(saved, "", "  "); err == nil {
		_ = os.WriteFile(settingsPath(), b, 0o644)
	}
	return nil
}

func getDB() (*sql.DB, ConnConfig, error) {
	mu.Lock()
	defer mu.Unlock()
	if db == nil {
		return nil, curConn, errors.New("ยังไม่ได้เชื่อมต่อฐานข้อมูล")
	}
	return db, curConn, nil
}

func loadSettings() ConnConfig {
	c := ConnConfig{Server: "localhost", Database: "eVoucherDB_V2", Auth: "windows"}
	if b, err := os.ReadFile(settingsPath()); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	return c
}

// ---------- HTTP ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
}

// กันเว็บอื่นยิง API ของเราผ่าน localhost: ต้องมี header เฉพาะ (เบราว์เซอร์จะบังคับ CORS preflight ซึ่งเราไม่อนุญาต)
func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if r.Header.Get("X-Voucher-Editor") != "1" {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			host, _, _ := net.SplitHostPort(r.Host)
			if host != "127.0.0.1" && host != "localhost" {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 4<<20))
	dec.UseNumber()
	return dec.Decode(v)
}

func reqCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 60*time.Second)
}

func main() {
	log.SetFlags(log.Ltime)
	mux := http.NewServeMux()
	sub, _ := fs.Sub(webFiles, "web")
	mux.Handle("/", http.FileServer(http.FS(sub)))
	registerAPI(mux)

	// เชื่อมต่ออัตโนมัติด้วยค่าที่ใช้ครั้งล่าสุด (เฉพาะ Windows auth เพราะไม่ได้เก็บรหัสผ่าน)
	if c := loadSettings(); c.Auth != "sql" {
		if err := connect(c); err != nil {
			fmt.Println("ยังเชื่อมต่อ", c.Server, "/", c.Database, "ไม่ได้:", err)
		}
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "5088"
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			log.Fatal(err)
		}
	}
	u := fmt.Sprintf("http://localhost:%d/", ln.Addr().(*net.TCPAddr).Port)
	fmt.Println("VoucherEditor กำลังทำงานที่", u)
	fmt.Println("ไฟล์ log สำหรับ undo:", logDir())
	fmt.Println("ปิดหน้าต่างนี้เมื่อเลิกใช้งาน")
	if os.Getenv("NO_BROWSER") == "" {
		go openBrowser(u)
	}
	srv := &http.Server{Handler: guard(mux), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.Serve(ln))
}

func openBrowser(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start()
}
