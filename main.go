package main

import (
	"bufio"
	"bytes"
	"context"
	"embed"
	"html/template"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"persian-words-searcher/internal/search"
)

//go:embed templates static
var embeddedFS embed.FS

type staticAsset struct {
	data        []byte
	contentType string
}

type server struct {
	engine      *search.Engine
	indexHTML   []byte
	helpHTML    []byte
	staticFiles map[string]staticAsset
	resultsPool sync.Pool
	jsonBufPool sync.Pool
}

func newServer(eng *search.Engine) (*server, error) {
	indexTmpl, err := template.ParseFS(embeddedFS, "templates/index.html")
	if err != nil {
		return nil, err
	}
	var indexBuf bytes.Buffer
	if err := indexTmpl.Execute(&indexBuf, struct {
		Categories []string
	}{
		Categories: search.Categories,
	}); err != nil {
		return nil, err
	}

	helpTmpl, err := template.ParseFS(embeddedFS, "templates/help.html")
	if err != nil {
		return nil, err
	}
	var helpBuf bytes.Buffer
	if err := helpTmpl.Execute(&helpBuf, nil); err != nil {
		return nil, err
	}

	staticFiles := make(map[string]staticAsset)
	entries, err := fs.ReadDir(embeddedFS, "static")
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		data, err := fs.ReadFile(embeddedFS, "static/"+name)
		if err != nil {
			return nil, err
		}
		ct := mime.TypeByExtension(filepath.Ext(name))
		if ct == "" {
			ct = "application/octet-stream"
		}
		staticFiles[name] = staticAsset{
			data:        data,
			contentType: ct,
		}
	}

	return &server{
		engine:      eng,
		indexHTML:   indexBuf.Bytes(),
		helpHTML:    helpBuf.Bytes(),
		staticFiles: staticFiles,
		resultsPool: sync.Pool{
			New: func() any {
				s := make([]string, 0, 256)
				return &s
			},
		},
		jsonBufPool: sync.Pool{
			New: func() any {
				b := bytes.NewBuffer(make([]byte, 0, 4096))
				return b
			},
		},
	}, nil
}

func (s *server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(s.indexHTML)))
	_, _ = w.Write(s.indexHTML)
}

func (s *server) handleHelp(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(s.helpHTML)))
	_, _ = w.Write(s.helpHTML)
}

func (s *server) handleStatic(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/static/")
	asset, ok := s.staticFiles[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", asset.contentType)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("Content-Length", strconv.Itoa(len(asset.data)))
	_, _ = w.Write(asset.data)
}

func appendJSONString(buf *bytes.Buffer, s string) {
	buf.WriteByte('"')
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		if start < i {
			buf.WriteString(s[start:i])
		}
		switch c {
		case '"':
			buf.WriteString(`\"`)
		case '\\':
			buf.WriteString(`\\`)
		case '\n':
			buf.WriteString(`\n`)
		case '\r':
			buf.WriteString(`\r`)
		case '\t':
			buf.WriteString(`\t`)
		default:
			buf.WriteString(`\u00`)
			const hex = "0123456789abcdef"
			buf.WriteByte(hex[c>>4])
			buf.WriteByte(hex[c&0x0f])
		}
		start = i + 1
	}
	if start < len(s) {
		buf.WriteString(s[start:])
	}
	buf.WriteByte('"')
}

func (s *server) handleSearch(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	q := r.URL.Query()
	letters := q.Get("letters")
	lengthStr := q.Get("length")
	category := q.Get("category")

	resPtr := s.resultsPool.Get().(*[]string)
	results := (*resPtr)[:0]

	results, valErr := s.engine.Search(letters, lengthStr, category, results)

	buf := s.jsonBufPool.Get().(*bytes.Buffer)
	buf.Reset()

	if valErr != nil {
		buf.WriteString(`{"results":[],"error":`)
		appendJSONString(buf, valErr.Message)
		buf.WriteString(`,"fields":[`)
		for i, f := range valErr.Fields {
			if i > 0 {
				buf.WriteByte(',')
			}
			appendJSONString(buf, f)
		}
		buf.WriteString(`],"server_ms":0}`)
	} else {
		buf.WriteString(`{"results":[`)
		for i, word := range results {
			if i > 0 {
				buf.WriteByte(',')
			}
			appendJSONString(buf, word)
		}
		elapsedMs := time.Since(start).Milliseconds()
		buf.WriteString(`],"count":`)
		buf.WriteString(strconv.Itoa(len(results)))
		buf.WriteString(`,"server_ms":`)
		buf.WriteString(strconv.FormatInt(elapsedMs, 10))
		buf.WriteByte('}')
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	_, _ = w.Write(buf.Bytes())

	// Return pooled buffers (avoid retaining oversized slices).
	if buf.Cap() <= 256*1024 {
		s.jsonBufPool.Put(buf)
	}
	if cap(results) <= 8192 {
		*resPtr = results[:0]
		s.resultsPool.Put(resPtr)
	}
}

// loadDotEnv reads KEY=VALUE pairs from path if it exists.
// Existing process environment variables take precedence.
func loadDotEnv(path string) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
	return scanner.Err()
}

func openListener() (net.Listener, string, func(), error) {
	sockPath := strings.TrimSpace(os.Getenv("UNIX_SOCKET"))
	addr := strings.TrimSpace(os.Getenv("ADDR"))
	if sockPath == "" && strings.HasPrefix(addr, "unix:") {
		sockPath = strings.TrimPrefix(addr, "unix:")
	}

	if sockPath != "" {
		if err := os.MkdirAll(filepath.Dir(sockPath), 0o755); err != nil {
			return nil, "", nil, err
		}
		if info, err := os.Stat(sockPath); err == nil && info.Mode()&os.ModeSocket != 0 {
			_ = os.Remove(sockPath)
		}
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			return nil, "", nil, err
		}
		mode := os.FileMode(0o666)
		if mStr := strings.TrimSpace(os.Getenv("SOCKET_MODE")); mStr != "" {
			if parsed, err := strconv.ParseUint(mStr, 8, 32); err == nil {
				mode = os.FileMode(parsed)
			}
		}
		_ = os.Chmod(sockPath, mode)
		cleanup := func() {
			_ = os.Remove(sockPath)
		}
		return ln, "unix://" + sockPath, cleanup, nil
	}

	if addr == "" {
		addr = "127.0.0.1:5000"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, "", nil, err
	}
	return ln, "http://" + ln.Addr().String(), func() {}, nil
}

func main() {
	if err := loadDotEnv(".env"); err != nil {
		log.Fatalf("failed to load .env: %v", err)
	}

	dbPath := strings.TrimSpace(os.Getenv("DB_PATH"))
	if dbPath == "" {
		dbPath = "words.db"
	}

	eng, err := search.LoadFromSQLite(dbPath)
	if err != nil {
		log.Fatalf("failed to load %s: %v", dbPath, err)
	}

	srv, err := newServer(eng)
	if err != nil {
		log.Fatalf("failed to initialize server: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", srv.handleIndex)
	mux.HandleFunc("/help", srv.handleHelp)
	mux.HandleFunc("/static/", srv.handleStatic)
	mux.HandleFunc("/search", srv.handleSearch)

	ln, listenLabel, cleanup, err := openListener()
	if err != nil {
		log.Fatalf("failed to bind listener: %v", err)
	}
	defer cleanup()

	httpServer := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 * 1024,
	}

	go func() {
		log.Printf("listening on %s", listenLabel)
		if err := httpServer.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(ctx)
}
