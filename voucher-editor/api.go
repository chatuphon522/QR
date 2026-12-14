package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

func registerAPI(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/conn", handleGetConn)
	mux.HandleFunc("POST /api/connect", handleConnect)
	mux.HandleFunc("GET /api/meta", handleMeta)
	mux.HandleFunc("GET /api/promotions", handlePromotions)
	mux.HandleFunc("GET /api/groups", handleGroups)
	mux.HandleFunc("GET /api/counts", handleCounts)
	mux.HandleFunc("POST /api/preview", handlePreview)
	mux.HandleFunc("POST /api/apply", handleApply)
	mux.HandleFunc("GET /api/history", handleHistory)
	mux.HandleFunc("GET /api/history/{id}", handleHistoryDetail)
	mux.HandleFunc("POST /api/undo", handleUndo)
}

func handleGetConn(w http.ResponseWriter, r *http.Request) {
	_, c, err := getDB()
	if err != nil {
		c = loadSettings()
	}
	c.Password = ""
	writeJSON(w, 200, map[string]any{"connected": err == nil, "conn": c, "logDir": logDir()})
}

func handleConnect(w http.ResponseWriter, r *http.Request) {
	var c ConnConfig
	if err := decode(r, &c); err != nil {
		fail(w, err)
		return
	}
	if c.Auth != "sql" {
		c.Auth = "windows"
	}
	if err := connect(c); err != nil {
		fail(w, err)
		return
	}
	handleGetConn(w, r)
}

func handleMeta(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{}
	for k, t := range tables {
		out[k] = t.Fields
	}
	writeJSON(w, 200, out)
}

func queryMaps(r *http.Request, q string, args ...any) ([]map[string]any, error) {
	d, _, err := getDB()
	if err != nil {
		return nil, err
	}
	ctx, cancel := reqCtx(r)
	defer cancel()
	rs, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	cols, _ := rs.Columns()
	var out []map[string]any
	for rs.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rs.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := map[string]any{}
		for i, c := range cols {
			m[c] = scalar(vals[i])
		}
		out = append(out, m)
	}
	return out, rs.Err()
}

func handlePromotions(w http.ResponseWriter, r *http.Request) {
	rows, err := queryMaps(r, `
SELECT CONVERT(varchar(36), p.PromotionID) AS id, p.PromotionCode AS code, p.PromotionName AS name,
       CONVERT(varchar(19), p.RedeemStart, 120) AS redeemStart, CONVERT(varchar(19), p.RedeemFinish, 120) AS redeemFinish,
       CAST(p.Active AS int) AS active, CAST(p.IsDelete AS int) AS isDelete, CAST(p.RunExpireReport AS int) AS runExpireReport,
       (SELECT COUNT(*) FROM Voucher v WHERE v.PromotionID = p.PromotionID) AS vouchers
FROM Promotion p
ORDER BY CASE WHEN ISNULL(p.RunExpireReport,0) = 0 AND ISNULL(p.IsDelete,0) = 0 THEN 0 ELSE 1 END, p.PromotionCode`)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, rows)
}

func handleGroups(w http.ResponseWriter, r *http.Request) {
	rows, err := queryMaps(r, `
SELECT VoucherGroup AS grp, COUNT(*) AS total,
  SUM(CASE WHEN ISNULL(IsDelete,0)=1 THEN 1 ELSE 0 END) AS deleted,
  SUM(CASE WHEN ISNULL(IsDelete,0)=0 AND StatusID=1 THEN 1 ELSE 0 END) AS s1,
  SUM(CASE WHEN ISNULL(IsDelete,0)=0 AND StatusID=2 THEN 1 ELSE 0 END) AS s2,
  SUM(CASE WHEN ISNULL(IsDelete,0)=0 AND StatusID=3 THEN 1 ELSE 0 END) AS s3,
  SUM(CASE WHEN ISNULL(IsDelete,0)=0 AND StatusID=4 THEN 1 ELSE 0 END) AS s4,
  SUM(CASE WHEN ISNULL(IsDelete,0)=0 AND StatusID=5 THEN 1 ELSE 0 END) AS s5,
  CONVERT(varchar(19), MIN(ExpireDateTime), 120) AS minExpire, CONVERT(varchar(19), MAX(ExpireDateTime), 120) AS maxExpire
FROM Voucher WHERE PromotionID = CONVERT(uniqueidentifier, @p0)
GROUP BY VoucherGroup ORDER BY VoucherGroup`, sql.Named("p0", r.URL.Query().Get("promotionId")))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, rows)
}

// จำนวนนับจริงจากตาราง Voucher ใช้เทียบ/ตั้งค่า Allotment ของแคมเปญ
// (จากข้อมูลจริง: AvailableAllotment = จำนวน StatusID=1 รวมใบที่ IsDelete, SoldAllotment = จำนวน Sold=1)
func handleCounts(w http.ResponseWriter, r *http.Request) {
	rows, err := queryMaps(r, `
SELECT COUNT(*) AS total,
  SUM(CASE WHEN StatusID=1 THEN 1 ELSE 0 END) AS available,
  SUM(CASE WHEN Sold=1 THEN 1 ELSE 0 END) AS sold,
  SUM(CASE WHEN Redeemed=1 THEN 1 ELSE 0 END) AS redeemed,
  SUM(CASE WHEN StatusID=5 OR Expired=1 THEN 1 ELSE 0 END) AS expired,
  SUM(CASE WHEN ISNULL(IsDelete,0)=1 THEN 1 ELSE 0 END) AS deleted
FROM Voucher WHERE PromotionID = CONVERT(uniqueidentifier, @p0)`, sql.Named("p0", r.URL.Query().Get("promotionId")))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, rows[0])
}

// ---------- ประวัติ / Undo ----------

var idRe = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9]{3}$`)

func readBatch(id string) (*Batch, error) {
	if !idRe.MatchString(id) {
		return nil, errors.New("รหัสรายการไม่ถูกต้อง")
	}
	data, err := os.ReadFile(filepath.Join(logDir(), id+".json"))
	if err != nil {
		return nil, err
	}
	var b Batch
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	if err := dec.Decode(&b); err != nil {
		return nil, err
	}
	return &b, nil
}

func allBatches() ([]*Batch, error) {
	files, _ := filepath.Glob(filepath.Join(logDir(), "*.json"))
	var out []*Batch
	for _, f := range files {
		id := strings.TrimSuffix(filepath.Base(f), ".json")
		b, err := readBatch(id)
		if err != nil {
			continue
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

func handleHistory(w http.ResponseWriter, r *http.Request) {
	bs, _ := allBatches()
	undone := map[string]string{}
	for _, b := range bs {
		if b.UndoOf != "" {
			undone[b.UndoOf] = b.ID
		}
	}
	var out []map[string]any
	for i, b := range bs {
		if i >= 300 {
			break
		}
		labels := []string{}
		for j, row := range b.Rows {
			if j >= 3 {
				labels = append(labels, "…")
				break
			}
			labels = append(labels, row.Label)
		}
		out = append(out, map[string]any{
			"id": b.ID, "time": b.Time, "user": b.User, "server": b.Server, "database": b.Database,
			"table": b.Table, "action": b.Action, "undoOf": b.UndoOf, "note": b.Note, "count": b.Count,
			"set": b.Set, "labels": strings.Join(labels, ", "), "undoneBy": undone[b.ID],
		})
	}
	writeJSON(w, 200, out)
}

func handleHistoryDetail(w http.ResponseWriter, r *http.Request) {
	b, err := readBatch(r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if len(b.Rows) > 3000 {
		b.Rows = b.Rows[:3000]
	}
	writeJSON(w, 200, b)
}

type UndoReq struct {
	ID    string `json:"id"`
	Force bool   `json:"force"` // ย้อนเฉพาะแถวที่ไม่มีใครแก้ต่อ
}

func handleUndo(w http.ResponseWriter, r *http.Request) {
	var req UndoReq
	if err := decode(r, &req); err != nil {
		fail(w, err)
		return
	}
	d, conn, err := getDB()
	if err != nil {
		fail(w, err)
		return
	}
	b, err := readBatch(req.ID)
	if err != nil {
		fail(w, err)
		return
	}
	if !strings.EqualFold(b.Server, conn.Server) || !strings.EqualFold(b.Database, conn.Database) {
		fail(w, fmt.Errorf("รายการนี้ทำบน %s / %s แต่ตอนนี้เชื่อมต่อ %s / %s อยู่", b.Server, b.Database, conn.Server, conn.Database))
		return
	}
	bs, _ := allBatches()
	for _, o := range bs {
		if o.UndoOf == b.ID {
			fail(w, fmt.Errorf("รายการนี้ถูก undo ไปแล้ว (รายการ %s)", o.ID))
			return
		}
	}
	t := tables[b.Table]
	if t == nil {
		fail(w, errors.New("ไม่รู้จักตาราง"))
		return
	}
	var conflicts []string
	ctx, cancel := reqCtx(r)
	defer cancel()
	nb, err := runLogged(ctx, d, conn, func(tx *sql.Tx) ([]LogRow, error) {
		var out []LogRow
		for _, row := range b.Rows {
			q := &qb{}
			var sets, conds []string
			var outCols []string
			var fields []Field
			for _, f := range t.Fields {
				oldV, ok := row.Old[f.Name]
				if !ok {
					continue
				}
				ov, err := normalize(f, oldV)
				if err != nil {
					return nil, err
				}
				nv, err := normalize(f, row.New[f.Name])
				if err != nil {
					return nil, err
				}
				fields = append(fields, f)
				col := "t.[" + f.Name + "]"
				sets = append(sets, "["+f.Name+"] = "+paramExpr(f, q.p(ov)))
				if nv == nil {
					conds = append(conds, col+" IS NULL")
				} else {
					conds = append(conds, col+" = "+paramExpr(f, q.p(nv)))
				}
				outCols = append(outCols, selExpr("deleted", f), selExpr("inserted", f))
			}
			if len(fields) == 0 {
				continue
			}
			stmt := fmt.Sprintf("UPDATE t SET %s OUTPUT %s FROM [%s] t WHERE t.[%s] = CONVERT(uniqueidentifier, %s) AND %s",
				strings.Join(sets, ", "), strings.Join(outCols, ", "), t.Name, t.Key, q.p(row.Key), strings.Join(conds, " AND "))
			rs, err := tx.QueryContext(ctx, stmt, q.args...)
			if err != nil {
				return nil, err
			}
			got := false
			for rs.Next() {
				vals := make([]any, len(outCols))
				ptrs := make([]any, len(vals))
				for i := range vals {
					ptrs[i] = &vals[i]
				}
				if err := rs.Scan(ptrs...); err != nil {
					rs.Close()
					return nil, err
				}
				lr := LogRow{Key: row.Key, Label: row.Label, Old: map[string]any{}, New: map[string]any{}}
				for i, f := range fields {
					lr.Old[f.Name] = scalar(vals[2*i])
					lr.New[f.Name] = scalar(vals[2*i+1])
				}
				out = append(out, lr)
				got = true
			}
			if err := rs.Err(); err != nil {
				rs.Close()
				return nil, err
			}
			rs.Close()
			if !got {
				conflicts = append(conflicts, row.Label)
			}
		}
		if len(conflicts) > 0 && !req.Force {
			return nil, errConflict
		}
		if len(out) == 0 {
			return nil, errors.New("ไม่มีแถวที่ย้อนได้ (ค่าปัจจุบันถูกแก้ต่อไปแล้วทั้งหมด)")
		}
		return out, nil
	}, Batch{Table: b.Table, Action: "undo", UndoOf: b.ID, Note: "undo " + b.ID})
	if errors.Is(err, errConflict) {
		writeJSON(w, 409, map[string]any{
			"error":     fmt.Sprintf("มี %d แถวที่ค่าปัจจุบันไม่ตรงกับค่าหลังแก้ (ถูกแก้ต่อโดยระบบหรือคนอื่น) ยังไม่ได้ย้อนอะไรเลย", len(conflicts)),
			"conflicts": conflicts,
		})
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "batch": nb.ID, "count": nb.Count, "skipped": conflicts})
}

var errConflict = errors.New("conflict")
