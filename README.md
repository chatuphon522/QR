# ดูตัวอย่างบิล (Bill Preview)

หน้าเว็บสำหรับดูตัวอย่างบิลตามเลขโต๊ะ ดึงข้อมูลจาก
`GET http://203.154.63.211/webapi76/pRoMiSeWebOrderingAPI.svc/get_billSummary?table_no=<เลขโต๊ะ>`
แล้วแสดงเป็นหน้าตาเหมือนใบเสร็จ (รายการจาก `orderAsBillDetail`, ข้อมูลโต๊ะ, จำนวนลูกค้า, เวลาบุฟเฟต์, ยอดสุทธิ)

## วิธีใช้แบบง่าย (Windows ไม่ต้องติดตั้งอะไร)

ดับเบิลคลิก `BillPreview.exe` เบราว์เซอร์จะเปิดหน้าบิลให้เอง ใส่ URL ของ API get_billSummary แล้วกด “เรียก API”
(หรือกด “วาง JSON” เพื่อวางผลลัพธ์เอง) บิลแสดงได้ 2 แบบ: แบบบิล (`orderAsBillDetail`) และแบบรายการเมนู (`orderMenu` + `orderPriceSummary`)
ปิดหน้าต่างสีดำเมื่อเลิกใช้
(ถ้า Windows ขึ้นเตือน SmartScreen ให้กด More info → Run anyway)

สร้างไฟล์ exe ใหม่จากโค้ด: `GOOS=windows GOARCH=amd64 go build -ldflags "-s -w" -o BillPreview.exe .`

## วิธีใช้แบบ Node.js

ต้องมี Node.js 18 ขึ้นไป (ไม่ต้อง `npm install`)

```bash
npm start            # หรือ node server.js
```

เปิด http://localhost:3000 แล้วกรอกเลขโต๊ะ หรือเปิดตรง ๆ ที่ `http://localhost:3000/?table=103`

- **รีเฟรชอัตโนมัติ** ทุก 15 วินาที (ติ๊กที่หน้าเว็บ)
- **โหมดตัวอย่าง** ใช้ข้อมูลใน `public/sample-103.json` ไม่เรียก API จริง (หรือเปิด `?demo=1`)
- **พิมพ์** จัดหน้าให้พอดีกระดาษ 80 มม.
- ดูข้อมูลดิบจาก API ได้ที่ด้านล่างของบิล

## ตั้งค่า

| ตัวแปร | ค่าเริ่มต้น |
|---|---|
| `PORT` | `3000` |
| `API_BASE` | `http://203.154.63.211/webapi76/pRoMiSeWebOrderingAPI.svc` |

## ทำไมต้องมี server.js

API ของร้านเป็น `http://` บน IP ตรง ๆ ถ้าเอาหน้าเว็บไปวางบนโฮสต์ที่เป็น `https://` (เช่น GitHub Pages)
เบราว์เซอร์จะบล็อก (mixed content) และอาจติด CORS ด้วย `server.js` จึงทำหน้าที่เป็น proxy:
หน้าเว็บเรียก `/api/bill?table_no=103` แล้วเซิร์ฟเวอร์ไปเรียก API ร้านให้

ถ้าอยากให้หน้าเว็บเรียก API ตรง ๆ (เช่นเปิดไฟล์ `public/index.html` จากเครื่อง หรือใส่ `?api=direct`)
จะใช้ได้ก็ต่อเมื่อ API ส่ง header CORS กลับมาเท่านั้น

หมายเหตุ: ฟิลด์ `data` ใน response เป็น JSON string จึงต้อง `JSON.parse` อีกรอบ (หน้าเว็บจัดการให้แล้ว)

## POS / WEB

แต่ละรายการจะขึ้นต้นด้วยที่มาของออเดอร์ ตาม `isOrderFromAPI`: `0` = **POS**, `1` = **WEB**
(แบบบิล `orderAsBillDetail` ไม่มีฟิลด์นี้ จึงจับคู่จากชื่อเมนูใน `orderMenu`)

## ใช้บนมือถือ / WebView

- หน้าเว็บปรับตามจอมือถืออัตโนมัติ
- `?embed=1` แสดงเฉพาะบิล ไม่มีแถบเครื่องมือ เหมาะกับ WebView
  เช่น `http://<IP เครื่อง PC>:3000/?embed=1&view=detail&table=103&refresh=15`
  - `view` = `both` | `detail` (แบบบิล) | `menu` (แบบรายการเมนู)
  - `url` = URL เต็มของ API, `table` = เปลี่ยน table_no, `refresh` = รีเฟรชทุกกี่วินาที
- BillPreview.exe เปิดให้มือถือใน Wi-Fi เดียวกันเข้าได้ (หน้าต่างสีดำจะบอก IP) ตั้ง `LOCAL_ONLY=1` ถ้าไม่ต้องการ
  proxy จะเรียกได้เฉพาะ URL ที่เป็น `get_billSummary`
- ถ้าแอพเรียก API เอง ส่ง JSON เข้าหน้าเว็บได้ด้วย `window.showBill(json)`
  (เช่น Android: `webView.evaluateJavascript("showBill(" + json + ")", null)`)
