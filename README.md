
# Persian Words Searcher
A high-performance Go web application for searching Persian words stored in an SQLite database.

<img width="2480" height="1062" alt="web page screenshot" src="https://github.com/user-attachments/assets/54d5596f-21ef-4a8b-826e-ddade08e65a8" />


## Categories
- همه (All)
- فحش ها (Insults)
- اسم دختر (Girl names)
- اسم پسر (Boy names)
- شغل ها (Jobs)
- رنگ ها (Colors)
- اسم ماشین (Car names)
- اسم حیوانات (Animal names)
- آمیرزا (Amirza)

## Requirements
- Go 1.22+

## Run the App
Start the server:
```bash
go run .
```
Or build and run the binary:
```bash
go build -o persian-words-searcher .
./persian-words-searcher
```
By default, the app runs on `http://127.0.0.1:5000/` (configurable via `ADDR`).

To listen on a Unix domain socket on Linux (e.g. behind Nginx or Caddy):
```bash
UNIX_SOCKET=/run/persianwordssearcher/web.sock ./persian-words-searcher
# or
ADDR=unix:/run/persianwordssearcher/web.sock ./persian-words-searcher
```
Optional `SOCKET_MODE` (octal, default `0666`) controls socket file permissions.

## API Endpoints

  

### `GET /`

Renders the index page with category selection.

  

### `GET /search`

Search for words based on filters.

**Query Parameters:**

-  `letters` (string) – available letters to build words

-  `length` (int) – filter by word length

-  `category` (string) – filter by category

**Response JSON:**

```json
{
  "results": ["علی", "لیلا"],
  "count": 2,
  "server_ms": 5
}

```
## Sources
- [jadijadi/persianwords](https://github.com/jadijadi/persianwords)
- [Digikala Magazine - Complete Amirza Guide](https://www.digikala.com/mag/complete-amirza-guide/)
