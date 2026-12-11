# Working with Apple Numbers files — lessons learned

## Reading `.numbers` files

- A `.numbers` file is a zip of IWA protobufs; readable without the Numbers app via
  `python3 -m pip install numbers-parser` ("unsupported version" warnings are benign).
- `Document(path)` → `doc.sheets[name].tables[0].rows(values_only=True)` for values.
- For formulas, use non-`values_only` rows and read `cell.formula` — this exposes
  structured header-name references (e.g. `=∂ time '...'`), which a plain `D÷C` view hides.
- Numbers caches formula results in the file; cached values may not match what the
  formula should produce, so trust the live app over the cache when debugging.

## Scripting the Numbers app (modern macOS)

- On modern Macs the app may not appear under the obvious name (iWork apps have shipped
  under alternate display names). Don't match on the app name — identify it by bundle id:
  `tell application id "com.apple.Numbers"`.
- The app is fully AppleScript-scriptable (`Numbers.sdef` in `Contents/Resources`).
  Key API facts:
  - Cell addressing works: `cell "E3" of table 1 of sheet "Sheet 1"`.
  - `formula` is **read-only**; to write a formula,
    `set value of cell "E3" ... to "=D3/..."` (text starting with `=`).
  - `value` / `formatted value` on date cells can throw coercion errors — wrap reads in
    `try` blocks or prefer `formatted value`.
  - `line` is a reserved word in AppleScript (can't be a variable name).
  - Cells can only be set within the table's existing column/row extent (writing past the
    table edge fails with -10006). Empty template rows/cols inside the table are usable
    as scratch space.
- Workflow: open doc via script → patch with `set value` → verify by reading values back →
  `save` → re-verify the on-disk file with numbers-parser.
  **Always `cp` a timestamped backup first.**

## The big gotcha: duration cells in formulas

- Subtracting two date cells yields a *duration* cell. Raw value is **seconds**, but when
  used as a **divisor**, Numbers coerces it to its *displayed unit*:
  `10m` → 10 (minutes), `1h 36m` → **1.6 (hours)**.
  Silent 60× unit flips once an interval crosses an hour.
- Multiplication and other ops keep raw seconds (`C3*1` → 600), but type-preserving tricks
  (`ABS(...)`, `/60`) don't make it a plain number — division still coerces.
- **Fix:** `=DUR2MINUTES(C3)` (also available: `DUR2SECONDS`, `DUR2HOURS`, `DUR2DAYS`,
  `DUR2MILLISECONDS`, `DUR2WEEKS`). Note it's `DUR2MINUTES`, *not* `DUR2MINS`
  (wrong name → `missing value`). Robust rate pattern: `=D3/DUR2MINUTES(C3)`.
- To probe a divisor's effective value empirically, put `=1/C3` in a scratch cell.

## Blank-cell hygiene

- Empty cells coerce to 0 in arithmetic (`=B8-B7` with blank B8 → −18.8).
  Guard template rows:
  - `=IF(A8="","",A8-A7)`
  - `=IF(OR(A8="",B8=""),"",D8/DUR2MINUTES(C8))`
- Empty rows then render blank instead of junk values, and fill in automatically
  once data arrives.
