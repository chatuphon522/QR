package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---------- นิยามตารางและคอลัมน์ที่แก้ได้ ----------

type Field struct {
	Name string `json:"name"`
	Kind string `json:"kind"` // bit, int, datetime
}

type Table struct {
	Name   string
	Key    string
	Label  string   // คอลัมน์ที่ใช้แสดง (VoucherCode / PromotionCode)
	Extra  []string // คอลัมน์เพิ่มเติมที่แสดงอย่างเดียว (นิพจน์ SQL AS ชื่อ)
	Fields []Field
}

var tables = map[string]*Table{
	"Voucher": {
		Name: "Voucher", Key: "VoucherID", Label: "VoucherCode",
		Extra: []string{
			"t.VoucherGroup AS VoucherGroup",
			"t.Sequence AS Sequence",
			"(SELECT TOP 1 p.PromotionCode FROM Promotion p WHERE p.PromotionID = t.PromotionID) AS PromotionCode",
		},
		Fields: []Field{
			{"StatusID", "int"}, {"Sold", "bit"}, {"Redeemed", "bit"}, {"Expired", "bit"}, {"Void", "bit"},
			{"Active", "bit"}, {"IsDelete", "bit"}, {"HoldForSale", "bit"},
			{"ExpireDateTime", "datetime"}, {"SoldDateTime", "datetime"}, {"RedeemedDateTime", "datetime"},
		},
	},
	"Promotion": {
		Name: "Promotion", Key: "PromotionID", Label: "PromotionCode",
		Extra: []string{"t.PromotionName AS PromotionName"},
		Fields: []Field{
			{"Active", "bit"}, {"IsDelete", "bit"}, {"RunExpireReport", "bit"},
			{"SaleStart", "datetime"}, {"SaleFinish", "datetime"}, {"RedeemStart", "datetime"}, {"RedeemFinish", "datetime"},
			{"InitialAllotment", "int"}, {"AvailableAllotment", "int"}, {"SoldAllotment", "int"}, {"RedeemAllotment", "int"},
		},
	},
}

func (t *Table) field(name string) (Field, bool) {
	for _, f := range t.Fields {
		if f.Name == name {
			return f, true
		}
	}
	return Field{}, false
}

const dtLayout = "2006-01-02 15:04:05.000"

var dtInputs = []string{
	"2006-01-02 15:04:05.000", "2006-01-02 15:04:05", "2006-01-02 15:04",
	"2006-01-02T15:04:05.000", "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02",
}

// normalize แปลงค่าจาก JSON/ฐานข้อมูลให้อยู่ในรูปมาตรฐาน: bit/int -> int64, datetime -> "yyyy-mm-dd hh:mi:ss.mmm", หรือ nil
func normalize(f Field, v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	switch f.Kind {
	case "bit", "int":
		var n int64
		switch x := v.(type) {
		case bool:
			if x {
				n = 1
			}
		case int64:
			n = x
		case int:
			n = int64(x)
		case float64:
			if x != math.Trunc(x) {
				return nil, fmt.Errorf("%s ต้องเป็นจำนวนเต็ม", f.Name)
			}
			n = int64(x)
		case json.Number:
			i, err := x.Int64()
			if err != nil {
				return nil, fmt.Errorf("%s ต้องเป็นจำนวนเต็ม", f.Name)
			}
			n = i
		case string:
			s := strings.TrimSpace(x)
			if s == "" {
				return nil, nil
			}
			i, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("%s ต้องเป็นตัวเลข", f.Name)
			}
			n = i
		default:
			return nil, fmt.Errorf("%s: ค่าไม่ถูกต้อง", f.Name)
		}
		if f.Kind == "bit" && n != 0 && n != 1 {
			return nil, fmt.Errorf("%s ต้องเป็น 0 หรือ 1", f.Name)
		}
		return n, nil
	case "datetime":
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%s: วันที่ไม่ถูกต้อง", f.Name)
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, nil
		}
		for _, l := range dtInputs {
			if t, err := time.Parse(l, s); err == nil {
				if t.Year() < 1753 || t.Year() > 9999 {
					return nil, fmt.Errorf("%s: ปีต้องอยู่ระหว่าง 1753-9999", f.Name)
				}
				return t.Format(dtLayout), nil
			}
		}
		return nil, fmt.Errorf("%s: รูปแบบวันที่ต้องเป็น yyyy-mm-dd hh:mm:ss", f.Name)
	}
	return nil, fmt.Errorf("%s: ชนิดไม่รู้จัก", f.Name)
}

// นิพจน์ SELECT ที่ให้ค่าออกมาเป็น int หรือ varchar เสมอ (สแกนง่าย ไม่มีปัญหา timezone)
func selExpr(prefix string, f Field) string {
	col := prefix + "." + "[" + f.Name + "]"
	switch f.Kind {
	case "datetime":
		return "CONVERT(varchar(23), " + col + ", 121)"
	default:
		return "CAST(" + col + " AS bigint)"
	}
}

func paramExpr(f Field, p string) string {
	if f.Kind == "datetime" {
		return "CONVERT(datetime, " + p + ", 121)"
	}
	return p
}

// ---------- ตัวกรอง ----------

type Filter struct {
	Table          string   `json:"table"`
	Codes          []string `json:"codes"`
	PromotionID    string   `json:"promotionId"`
	Groups         []int64  `json:"groups"`
	Statuses       []int64  `json:"statuses"`
	Sold           *int64   `json:"sold"`
	Redeemed       *int64   `json:"redeemed"`
	Expired        *int64   `json:"expired"`
	IncludeDeleted bool     `json:"includeDeleted"`
}

type qb struct {
	args []any
}

func (q *qb) p(v any) string {
	q.args = append(q.args, sql.Named(fmt.Sprintf("p%d", len(q.args)), v))
	return fmt.Sprintf("@p%d", len(q.args)-1)
}

func cleanCodes(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range in {
		c = strings.TrimSpace(c)
		if c != "" && !seen[strings.ToUpper(c)] {
			seen[strings.ToUpper(c)] = true
			out = append(out, c)
		}
	}
	return out
}

func (f *Filter) where(t *Table, q *qb) (string, error) {
	var conds []string
	f.Codes = cleanCodes(f.Codes)
	pid := strings.TrimSpace(f.PromotionID)
	if t.Name == "Promotion" {
		if pid == "" {
			return "", errors.New("ต้องเลือกแคมเปญ")
		}
		return "t.PromotionID = CONVERT(uniqueidentifier, " + q.p(pid) + ")", nil
	}
	if len(f.Codes) == 0 && pid == "" {
		return "", errors.New("ต้องใส่รหัส voucher หรือเลือกแคมเปญ (กันการแก้ทั้งตาราง)")
	}
	if len(f.Codes) > 1000 {
		return "", errors.New("ใส่รหัสได้ครั้งละไม่เกิน 1000 รหัส")
	}
	if len(f.Codes) > 0 {
		var ps []string
		for _, c := range f.Codes {
			ps = append(ps, q.p(c))
		}
		conds = append(conds, "t.VoucherCode IN ("+strings.Join(ps, ",")+")")
	}
	if pid != "" {
		conds = append(conds, "t.PromotionID = CONVERT(uniqueidentifier, "+q.p(pid)+")")
	}
	inList := func(col string, xs []int64) {
		if len(xs) == 0 {
			return
		}
		var ps []string
		for _, x := range xs {
			ps = append(ps, q.p(x))
		}
		conds = append(conds, col+" IN ("+strings.Join(ps, ",")+")")
	}
	inList("t.VoucherGroup", f.Groups)
	inList("ISNULL(t.StatusID, 0)", f.Statuses)
	tri := func(col string, v *int64) {
		if v != nil {
			conds = append(conds, "ISNULL(t.["+col+"], 0) = "+q.p(*v))
		}
	}
	tri("Sold", f.Sold)
	tri("Redeemed", f.Redeemed)
	tri("Expired", f.Expired)
	// ระบุรหัสตรง ๆ ให้เห็นทุกใบรวมที่ถูกลบ ส่วนแบบทั้งกลุ่มตัดใบที่ IsDelete=1 ออกเว้นแต่เลือกไว้
	if !f.IncludeDeleted && len(f.Codes) == 0 {
		conds = append(conds, "ISNULL(t.IsDelete, 0) = 0")
	}
	return strings.Join(conds, " AND "), nil
}

// ---------- ค่าที่จะตั้ง ----------

type SetVal struct {
	Field  Field
	Value  any  // ค่าที่ normalize แล้ว
	BySold bool // StatusID ตาม Sold: Sold=1 -> 2, อื่น ๆ -> 1
}

func parseSet(t *Table, raw map[string]any) ([]SetVal, error) {
	var out []SetVal
	for _, f := range t.Fields { // เรียงตามลำดับคอลัมน์ ให้ผลคงที่
		v, ok := raw[f.Name]
		if !ok {
			continue
		}
		if t.Name == "Voucher" && f.Name == "StatusID" {
			if s, ok := v.(string); ok && s == "bySold" {
				out = append(out, SetVal{Field: f, BySold: true})
				continue
			}
		}
		nv, err := normalize(f, v)
		if err != nil {
			return nil, err
		}
		if f.Name == "StatusID" && nv != nil && (nv.(int64) < 1 || nv.(int64) > 5) {
			return nil, errors.New("StatusID ต้องเป็น 1-5")
		}
		out = append(out, SetVal{Field: f, Value: nv})
	}
	for k := range raw {
		if _, ok := t.field(k); !ok {
			return nil, fmt.Errorf("แก้คอลัมน์ %s ไม่ได้", k)
		}
	}
	return out, nil
}

func applySet(set []SetVal, before map[string]any) map[string]any {
	after := map[string]any{}
	for k, v := range before {
		after[k] = v
	}
	for _, s := range set {
		if !s.BySold {
			after[s.Field.Name] = s.Value
		}
	}
	for _, s := range set {
		if s.BySold {
			if sold, _ := after["Sold"].(int64); sold == 1 {
				after[s.Field.Name] = int64(2)
			} else {
				after[s.Field.Name] = int64(1)
			}
		}
	}
	return after
}

// ---------- อ่านแถว ----------

type Row struct {
	Key    string         `json:"key"`
	Label  string         `json:"label"`
	Extra  map[string]any `json:"extra"`
	Before map[string]any `json:"before"`
	After  map[string]any `json:"after,omitempty"`
	Diff   []string       `json:"diff,omitempty"`
}

func selectRows(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, t *Table, where string, args []any, limit int) ([]Row, error) {
	cols := []string{"CONVERT(varchar(36), t.[" + t.Key + "])", "ISNULL(t.[" + t.Label + "], '')"}
	cols = append(cols, t.Extra...)
	for _, f := range t.Fields {
		cols = append(cols, selExpr("t", f))
	}
	order := "t.[" + t.Label + "]"
	if t.Name == "Voucher" {
		order = "t.VoucherGroup, t.Sequence, t.VoucherCode"
	}
	sqlText := fmt.Sprintf("SELECT TOP (%d) %s FROM [%s] t WHERE %s ORDER BY %s", limit, strings.Join(cols, ", "), t.Name, where, order)
	rs, err := q.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Row{}
	n := 2 + len(t.Extra) + len(t.Fields)
	for rs.Next() {
		vals := make([]any, n)
		ptrs := make([]any, n)
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rs.Scan(ptrs...); err != nil {
			return nil, err
		}
		r := Row{Key: asString(vals[0]), Label: asString(vals[1]), Extra: map[string]any{}, Before: map[string]any{}}
		for i, e := range t.Extra {
			name := e[strings.LastIndex(e, " ")+1:]
			r.Extra[name] = scalar(vals[2+i])
		}
		for i, f := range t.Fields {
			r.Before[f.Name] = scalar(vals[2+len(t.Extra)+i])
		}
		out = append(out, r)
	}
	return out, rs.Err()
}

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

func scalar(v any) any {
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	return v
}

func equalVal(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

// ---------- Preview ----------

type EditReq struct {
	Filter   Filter         `json:"filter"`
	Set      map[string]any `json:"set"`
	Expected *int           `json:"expected"`
	Note     string         `json:"note"`
}

type Combo struct {
	Key string `json:"key"`
	N   int    `json:"n"`
}

var comboFields = map[string][]string{
	"Voucher":   {"StatusID", "Sold", "Redeemed", "Expired", "Void", "Active", "IsDelete", "HoldForSale"},
	"Promotion": {"Active", "IsDelete", "RunExpireReport"},
}

func combos(t *Table, rows []Row, after bool) []Combo {
	m := map[string]int{}
	for _, r := range rows {
		src := r.Before
		if after {
			src = r.After
		}
		var parts []string
		for _, f := range comboFields[t.Name] {
			parts = append(parts, fmt.Sprintf("%s=%v", f, nz(src[f])))
		}
		m[strings.Join(parts, " ")]++
	}
	out := []Combo{}
	for k, n := range m {
		out = append(out, Combo{k, n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].N > out[j].N || (out[i].N == out[j].N && out[i].Key < out[j].Key) })
	return out
}

func nz(v any) any {
	if v == nil {
		return "NULL"
	}
	return v
}

const maxRows = 20000

func handlePreview(w http.ResponseWriter, r *http.Request) {
	var req EditReq
	if err := decode(r, &req); err != nil {
		fail(w, err)
		return
	}
	d, _, err := getDB()
	if err != nil {
		fail(w, err)
		return
	}
	t := tables[req.Filter.Table]
	if t == nil {
		fail(w, errors.New("ไม่รู้จักตาราง"))
		return
	}
	set, err := parseSet(t, req.Set)
	if err != nil {
		fail(w, err)
		return
	}
	q := &qb{}
	where, err := req.Filter.where(t, q)
	if err != nil {
		fail(w, err)
		return
	}
	ctx, cancel := reqCtx(r)
	defer cancel()
	rows, err := selectRows(ctx, d, t, where, q.args, maxRows+1)
	if err != nil {
		fail(w, err)
		return
	}
	if len(rows) > maxRows {
		fail(w, fmt.Errorf("ตรงเงื่อนไขเกิน %d แถว กรุณากรองให้แคบลง", maxRows))
		return
	}
	changed := 0
	for i := range rows {
		rows[i].After = applySet(set, rows[i].Before)
		for _, f := range t.Fields {
			if !equalVal(rows[i].Before[f.Name], rows[i].After[f.Name]) {
				rows[i].Diff = append(rows[i].Diff, f.Name)
			}
		}
		if len(rows[i].Diff) > 0 {
			changed++
		}
	}
	notFound := []string{}
	if len(req.Filter.Codes) > 0 {
		found := map[string]bool{}
		for _, r := range rows {
			found[strings.ToUpper(r.Label)] = true
		}
		for _, c := range req.Filter.Codes {
			if !found[strings.ToUpper(c)] {
				notFound = append(notFound, c)
			}
		}
	}
	sample := rows
	if len(sample) > 500 {
		sample = sample[:500]
	}
	writeJSON(w, 200, map[string]any{
		"count": len(rows), "changed": changed, "rows": sample, "notFound": notFound,
		"before": combos(t, rows, false), "after": combos(t, rows, true),
	})
}

// ---------- Apply ----------

func handleApply(w http.ResponseWriter, r *http.Request) {
	var req EditReq
	if err := decode(r, &req); err != nil {
		fail(w, err)
		return
	}
	d, conn, err := getDB()
	if err != nil {
		fail(w, err)
		return
	}
	t := tables[req.Filter.Table]
	if t == nil {
		fail(w, errors.New("ไม่รู้จักตาราง"))
		return
	}
	set, err := parseSet(t, req.Set)
	if err != nil {
		fail(w, err)
		return
	}
	if len(set) == 0 {
		fail(w, errors.New("ยังไม่ได้เลือกคอลัมน์ที่จะแก้"))
		return
	}
	if req.Expected == nil {
		fail(w, errors.New("ต้อง preview ก่อน"))
		return
	}
	q := &qb{}
	where, err := req.Filter.where(t, q)
	if err != nil {
		fail(w, err)
		return
	}
	var sets []string
	for _, s := range set {
		col := "[" + s.Field.Name + "]"
		if s.BySold {
			soldExpr := "ISNULL(t.Sold, 0)"
			for _, o := range set {
				if o.Field.Name == "Sold" {
					soldExpr = "ISNULL(" + q.p(o.Value) + ", 0)"
				}
			}
			sets = append(sets, col+" = CASE WHEN "+soldExpr+" = 1 THEN 2 ELSE 1 END")
		} else {
			sets = append(sets, col+" = "+paramExpr(s.Field, q.p(s.Value)))
		}
	}
	outCols := []string{"CONVERT(varchar(36), inserted.[" + t.Key + "])", "ISNULL(inserted.[" + t.Label + "], '')"}
	for _, s := range set {
		outCols = append(outCols, selExpr("deleted", s.Field), selExpr("inserted", s.Field))
	}
	stmt := fmt.Sprintf("UPDATE t SET %s OUTPUT %s FROM [%s] t WHERE %s",
		strings.Join(sets, ", "), strings.Join(outCols, ", "), t.Name, where)

	ctx, cancel := reqCtx(r)
	defer cancel()
	batch, err := runLogged(ctx, d, conn, func(tx *sql.Tx) ([]LogRow, error) {
		rs, err := tx.QueryContext(ctx, stmt, q.args...)
		if err != nil {
			return nil, err
		}
		defer rs.Close()
		var out []LogRow
		for rs.Next() {
			vals := make([]any, len(outCols))
			ptrs := make([]any, len(vals))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rs.Scan(ptrs...); err != nil {
				return nil, err
			}
			lr := LogRow{Key: asString(vals[0]), Label: asString(vals[1]), Old: map[string]any{}, New: map[string]any{}}
			for i, s := range set {
				lr.Old[s.Field.Name] = scalar(vals[2+2*i])
				lr.New[s.Field.Name] = scalar(vals[3+2*i])
			}
			out = append(out, lr)
		}
		if err := rs.Err(); err != nil {
			return nil, err
		}
		if len(out) != *req.Expected {
			return nil, fmt.Errorf("จำนวนแถวเปลี่ยนไปตั้งแต่ preview (preview %d แถว ตอนนี้ %d แถว) ยกเลิกการแก้ไขแล้ว กรุณา preview ใหม่", *req.Expected, len(out))
		}
		return out, nil
	}, Batch{Table: t.Name, Action: "edit", Note: req.Note, Filter: req.Filter, Set: req.Set})
	if err != nil {
		fail(w, err)
		return
	}
	codes := []string{}
	if len(batch.Rows) <= 1000 {
		for _, r := range batch.Rows {
			codes = append(codes, r.Label)
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true, "batch": batch.ID, "count": len(batch.Rows), "codes": codes})
}

// ---------- Log + transaction ----------

type LogRow struct {
	Key   string         `json:"key"`
	Label string         `json:"label"`
	Old   map[string]any `json:"old"`
	New   map[string]any `json:"new"`
}

type Batch struct {
	ID       string         `json:"id"`
	Time     string         `json:"time"`
	User     string         `json:"user"`
	Server   string         `json:"server"`
	Database string         `json:"database"`
	Table    string         `json:"table"`
	Action   string         `json:"action"` // edit / undo
	UndoOf   string         `json:"undoOf,omitempty"`
	Note     string         `json:"note,omitempty"`
	Filter   any            `json:"filter,omitempty"`
	Set      map[string]any `json:"set,omitempty"`
	Count    int            `json:"count"`
	Rows     []LogRow       `json:"rows,omitempty"`
}

// runLogged: เปิด transaction สั้น ๆ, ตั้ง LOCK_TIMEOUT, รัน fn, เขียน log ลงดิสก์, แล้ว commit
// ถ้ามีอะไรผิดพลาด ณ จุดใด จะ rollback เสมอ (defer) และไม่มี transaction ค้าง
func runLogged(ctx context.Context, d *sql.DB, conn ConnConfig, fn func(*sql.Tx) ([]LogRow, error), b Batch) (*Batch, error) {
	c, err := d.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, "SET LOCK_TIMEOUT 8000; SET XACT_ABORT ON;"); err != nil {
		return nil, err
	}
	tx, err := c.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() // ไม่มีผลถ้า commit แล้ว
	rows, err := fn(tx)
	if err != nil {
		if strings.Contains(err.Error(), "Lock request time out") {
			return nil, errors.New("ตารางถูกล็อกอยู่โดย session อื่น (อาจมี BEGIN TRAN ค้างใน SSMS) ยกเลิกการแก้ไขแล้ว: " + err.Error())
		}
		return nil, err
	}
	now := time.Now()
	b.ID = now.Format("20060102-150405") + fmt.Sprintf("-%03d", now.Nanosecond()/1e6)
	b.Time = now.Format("2006-01-02 15:04:05")
	b.User = currentUser()
	b.Server, b.Database = conn.Server, conn.Database
	b.Rows = rows
	b.Count = len(rows)
	path := filepath.Join(logDir(), b.ID+".json")
	if err := writeBatch(path, &b); err != nil {
		return nil, fmt.Errorf("เขียนไฟล์ log ไม่ได้ จึงยกเลิกการแก้ไข: %w", err)
	}
	if err := tx.Commit(); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	return &b, nil
}

func writeBatch(path string, b *Batch) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(b, "", " ")
	if err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func currentUser() string {
	for _, k := range []string{"USERNAME", "USER"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}
