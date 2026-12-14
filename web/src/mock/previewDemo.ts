/**
 * A stand-in "test version" for mock mode, framed inline (srcdoc, no scripts)
 * because there is no preview proxy to reach. Live mode frames the real test
 * version from the preview proxy's own origin instead.
 */
function esc(s: string): string {
  return s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
}

const CONTENT: Record<string, { title: string; intro: string; head: string[]; rows: string[][]; action: string }> = {
  "invoice-reminders": {
    title: "Overdue invoices",
    intro: "Reminders go out every morning at 08:00 for invoices 7 or more days overdue.",
    head: ["Invoice", "Customer", "Amount", "Overdue"],
    rows: [
      ["INV-1042", "Northwind Traders", "£1,204.50", "12 days"],
      ["INV-1047", "Contoso Ltd", "£380.00", "9 days"],
      ["INV-1051", "Fabrikam", "£2,960.00", "8 days"],
      ["INV-1055", "Tailspin Toys", "£90.00", "3 days"],
      ["INV-1056", "Litware", "£45.00", "1 day"],
    ],
    action: "Send reminders now",
  },
  "lunch-poll": {
    title: "Friday lunch",
    intro: "Last week: Thai Garden (7 votes). Voting closes Thursday at 15:00.",
    head: ["Place", "Votes"],
    rows: [
      ["Pizza Place", "3"],
      ["Thai Garden", "2"],
      ["Burrito Bar", "1"],
    ],
    action: "Vote",
  },
};

export function demoPreviewHtml(appName: string): string {
  const c = CONTENT[appName] ?? {
    title: "Expenses",
    intro: "Upload a receipt and it's added to this month's total.",
    head: ["Date", "Who", "What", "Amount"],
    rows: [
      ["2 Dec", "Ava Chen", "Train to Leeds", "£64.20"],
      ["1 Dec", "Sam Ortiz", "Team lunch", "£112.00"],
      ["28 Nov", "Dana Lee", "Monitor stand", "£39.99"],
    ],
    action: "Upload a receipt",
  };
  const rows = c.rows.map((r) => `<tr>${r.map((cell) => `<td>${esc(cell)}</td>`).join("")}</tr>`).join("");
  return `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<style>
*{box-sizing:border-box}body{margin:0;font-family:system-ui,-apple-system,Segoe UI,Roboto,sans-serif;color:#111827;background:#f9fafb}
header{background:#1e3a8a;color:#fff;padding:14px 24px;font-weight:700;display:flex;justify-content:space-between;align-items:center;gap:12px}
header span{font-weight:400;font-size:13px;opacity:.85}
main{padding:24px;max-width:960px;margin:0 auto}h1{font-size:22px;margin:0 0 6px}p{color:#4b5563;margin:0 0 18px}
.card{background:#fff;border:1px solid #e5e7eb;border-radius:12px;overflow:auto}
table{width:100%;border-collapse:collapse;font-size:14px}th,td{text-align:left;padding:10px 14px;border-bottom:1px solid #f0f1f3;white-space:nowrap}
th{font-size:12px;text-transform:uppercase;letter-spacing:.04em;color:#6b7280;background:#f9fafb}
button{margin-top:16px;background:#1d4ed8;color:#fff;border:0;border-radius:8px;padding:10px 16px;font-weight:600;font-size:14px}
.tag{display:inline-block;background:#fef3c7;color:#92400e;border-radius:999px;padding:2px 10px;font-size:12px;font-weight:600}
</style></head><body>
<header>${esc(appName)} <span class="tag">Test version</span></header>
<main><h1>${esc(c.title)}</h1><p>${esc(c.intro)}</p>
<div class="card"><table><thead><tr>${c.head.map((h) => `<th>${esc(h)}</th>`).join("")}</tr></thead><tbody>${rows}</tbody></table></div>
<button type="button">${esc(c.action)}</button></main></body></html>`;
}
