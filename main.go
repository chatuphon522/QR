// โปรแกรมดูตัวอย่างบิลแบบไฟล์เดียว (ไม่ต้องติดตั้ง Node.js)
// ดับเบิลคลิก BillPreview.exe แล้วเบราว์เซอร์จะเปิดหน้าบิลให้เอง
package main

import (
	"embed"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

//go:embed public
var publicFiles embed.FS

var tableRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,20}$`)

func apiBase() string {
	if v := os.Getenv("API_BASE"); v != "" {
		return v
	}
	return "http://203.154.63.211/webapi76/pRoMiSeWebOrderingAPI.svc"
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	io.WriteString(w, body)
}

func billHandler(client *http.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		table := r.URL.Query().Get("table_no")
		if !tableRe.MatchString(table) {
			writeJSON(w, 400, `{"code":"-1","message":"เลขโต๊ะไม่ถูกต้อง"}`)
			return
		}
		resp, err := client.Get(apiBase() + "/get_billSummary?table_no=" + url.QueryEscape(table))
		if err != nil {
			writeJSON(w, 502, fmt.Sprintf(`{"code":"-1","message":%q}`, "เรียก API ไม่สำเร็จ: "+err.Error()))
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
		status := 200
		if resp.StatusCode >= 400 {
			status = 502
		}
		writeJSON(w, status, string(body))
	}
}

// เรียก URL ใดก็ได้ที่ผู้ใช้ใส่ (http/https) แล้วส่งผลลัพธ์กลับ ใช้แทน CORS
func fetchHandler(client *http.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		target, err := url.Parse(r.URL.Query().Get("url"))
		if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
			writeJSON(w, 400, `{"code":"-1","message":"URL ต้องขึ้นต้นด้วย http:// หรือ https://"}`)
			return
		}
		// เปิดให้มือถือในวงเดียวกันใช้ได้ จึงจำกัดให้เรียกได้เฉพาะ API get_billSummary
		if !strings.Contains(strings.ToLower(target.Path), "get_billsummary") {
			writeJSON(w, 400, `{"code":"-1","message":"รองรับเฉพาะ URL ของ get_billSummary"}`)
			return
		}
		resp, err := client.Get(target.String())
		if err != nil {
			writeJSON(w, 502, fmt.Sprintf(`{"code":"-1","message":%q}`, "เรียก API ไม่สำเร็จ: "+err.Error()))
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
		status := 200
		if resp.StatusCode >= 400 {
			status = 502
		}
		writeJSON(w, status, string(body))
	}
}

func lanIPs() []string {
	var out []string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil && !n.IP.IsLinkLocalUnicast() {
			out = append(out, n.IP.String())
		}
	}
	return out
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

func main() {
	sub, _ := fs.Sub(publicFiles, "public")
	mux := http.NewServeMux()
	client := &http.Client{Timeout: 15 * time.Second}
	mux.HandleFunc("/api/bill", billHandler(client))
	mux.HandleFunc("/api/fetch", fetchHandler(client))
	mux.Handle("/", http.FileServer(http.FS(sub)))

	port := os.Getenv("PORT")
	if port == "" {
		port = "3000"
	}
	host := "0.0.0.0" // ให้มือถือใน Wi-Fi เดียวกันเปิดได้ (ตั้ง LOCAL_ONLY=1 เพื่อเปิดเฉพาะเครื่องนี้)
	if os.Getenv("LOCAL_ONLY") != "" {
		host = "127.0.0.1"
	}
	ln, err := net.Listen("tcp", host+":"+port)
	if err != nil { // พอร์ตไม่ว่าง ให้ระบบเลือกพอร์ตให้
		ln, err = net.Listen("tcp", host+":0")
		if err != nil {
			fmt.Println("เปิดโปรแกรมไม่ได้:", err)
			time.Sleep(10 * time.Second)
			os.Exit(1)
		}
	}
	p := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	addr := "http://localhost:" + p + "/"
	fmt.Println("ดูตัวอย่างบิล กำลังทำงานที่", addr)
	if host != "127.0.0.1" {
		for _, ip := range lanIPs() {
			fmt.Printf("เปิดจากมือถือ (Wi-Fi เดียวกัน): http://%s:%s/?embed=1&table=103\n", ip, p)
		}
	}
	fmt.Println("ปิดหน้าต่างนี้เมื่อต้องการปิดโปรแกรม")
	if os.Getenv("NO_BROWSER") == "" {
		openBrowser(addr)
	}
	if err := http.Serve(ln, mux); err != nil {
		fmt.Println(err)
	}
}
