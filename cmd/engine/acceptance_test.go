// Приёмочный тест тикета Go P1.2, часть 2: cmd/engine — запуск, база, остановка.
//
// Скопируй файл в interline-engine/cmd/engine/. Не меняй его.
// Запуск — нужен Postgres из compose (P1.1):
//
//	ENGINE_DATABASE_URL="postgres://engine:<пароль>@127.0.0.1:5433/engine?sslmode=disable" \
//	  go test ./cmd/engine -run Acceptance -race -count=1 -v
//
// Без ENGINE_DATABASE_URL тесты с базой пропускаются, остальные работают всегда.
// Тесты с базой — в своей схеме p12_acceptance: твои миграции, свои строки, в конце схема удаляется.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/hellprise/interline-engine/migrations"
)

const (
	acceptSchema = "p12_acceptance"
	acceptApp    = "p12_acceptance_run" // application_name соединений run: по нему видно, закрыт ли пул
)

// acceptDB готовит схему acceptSchema и возвращает пул администратора и адрес базы для run.
func acceptDB(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	dsn := os.Getenv("ENGINE_DATABASE_URL")
	if dsn == "" {
		t.Skip("ENGINE_DATABASE_URL не задан: подними базу (docker compose up -d) и задай переменную")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme == "" {
		t.Fatalf("ENGINE_DATABASE_URL — нужен адрес вида postgres://…: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("ENGINE_DATABASE_URL: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+acceptSchema+" CASCADE"); err != nil {
			t.Errorf("удалить схему %s: %v", acceptSchema, err)
		}
		admin.Close()
	})
	for _, sql := range []string{"DROP SCHEMA IF EXISTS " + acceptSchema + " CASCADE", "CREATE SCHEMA " + acceptSchema} {
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	q := u.Query()
	q.Set("search_path", acceptSchema) // pgx передаёт его серверу при подключении
	u.RawQuery = q.Encode()
	migCfg, err := pgxpool.ParseConfig(u.String())
	if err != nil {
		t.Fatal(err)
	}
	migPool, err := pgxpool.NewWithConfig(ctx, migCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer migPool.Close()
	db := stdlib.OpenDBFromPool(migPool)
	defer func() { _ = db.Close() }()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		t.Fatalf("goose.NewProvider: %v", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("миграции: %v", err)
	}
	if _, err := migPool.Exec(ctx, `INSERT INTO seat_inventory (flight_key, cabin, seats_total, seats_held) VALUES
		('V8-220-2026-11-02', 'economy', 150, 148), ('V8-220-2026-11-02', 'business', 20, 0)`); err != nil {
		t.Fatalf("строки теста: %v", err)
	}

	q.Set("application_name", acceptApp)
	u.RawQuery = q.Encode()
	return admin, u.String()
}

// acceptConns — сколько соединений run открыто в базе.
func acceptConns(t *testing.T, admin *pgxpool.Pool) int {
	t.Helper()
	var n int
	err := admin.QueryRow(context.Background(), "SELECT count(*) FROM pg_stat_activity WHERE application_name = $1", acceptApp).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// acceptNoConns ждёт до 2 секунд, пока соединения run не закроются.
func acceptNoConns(t *testing.T, admin *pgxpool.Pool, when string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for acceptConns(t, admin) > 0 {
		if time.Now().After(deadline) {
			t.Errorf("%s, а соединения с базой открыты: %d. Пул не закрыт", when, acceptConns(t, admin))
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func acceptEnv(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

// acceptServer — запущенный в тесте run.
type acceptServer struct {
	addr string
	stop context.CancelFunc
	done chan error // сюда придёт результат run
}

// acceptStart запускает run на свободном порту и ждёт строку listening.
func acceptStart(t *testing.T, dsn string) acceptServer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	pr, pw := io.Pipe()
	s := acceptServer{stop: cancel, done: make(chan error, 1)}
	getenv := acceptEnv(map[string]string{"ENGINE_ADDR": "127.0.0.1:0", "ENGINE_DATABASE_URL": dsn})
	go func() {
		err := run(ctx, getenv, pw)
		s.done <- err
		_ = pw.CloseWithError(fmt.Errorf("run вернулся: %v", err))
	}()
	lines := make(chan string, 1)
	go func() {
		r := bufio.NewReader(pr)
		line, err := r.ReadString('\n')
		if err != nil {
			line = "ошибка чтения: " + err.Error()
		}
		lines <- line
		_, _ = io.Copy(io.Discard, r)
	}()
	select {
	case line := <-lines:
		m := regexp.MustCompile(`^listening on (127\.0\.0\.1:\d+)\n$`).FindStringSubmatch(line)
		if m == nil || strings.HasSuffix(m[1], ":0") {
			t.Fatalf("первая строка %q, want «listening on 127.0.0.1:<порт>», порт — настоящий", line)
		}
		s.addr = m[1]
		if strings.HasSuffix(s.addr, ":8080") {
			t.Fatal("сервер встал на 8080, а в ENGINE_ADDR просили :0")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("за 5 секунд run не напечатал «listening on …»")
	}
	return s
}

// waitStop ждёт, что run вернётся без ошибки и порт закроется.
func (s acceptServer) waitStop(t *testing.T) {
	t.Helper()
	select {
	case err := <-s.done:
		if err != nil {
			t.Errorf("run: %v, want nil: остановка по просьбе — не ошибка", err)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("run не остановился за 7 секунд")
	}
	if conn, err := net.DialTimeout("tcp", s.addr, time.Second); err == nil {
		_ = conn.Close()
		t.Error("run вернулся, а порт ещё принимает соединения")
	}
}

var acceptClient = &http.Client{Timeout: 3 * time.Second}

// acceptGet делает запрос и возвращает статус и тело.
func acceptGet(t *testing.T, addr, target string) (int, string) {
	t.Helper()
	res, err := acceptClient.Get("http://" + addr + target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

// Весь путь: HTTP → обработчик → репозиторий → Postgres. Потом остановка и закрытый пул.
func TestAcceptanceRun(t *testing.T) {
	admin, dsn := acceptDB(t)
	s := acceptStart(t, dsn)

	status, body := acceptGet(t, s.addr, "/v1/flights/V8-220-2026-11-02/availability")
	want := `{"flightKey":"V8-220-2026-11-02","cabins":[{"cabin":"business","available":20},{"cabin":"economy","available":2}]}`
	var got, exp any
	_ = json.Unmarshal([]byte(body), &got)
	_ = json.Unmarshal([]byte(want), &exp)
	if status != http.StatusOK || !reflect.DeepEqual(got, exp) {
		t.Errorf("рейс из базы → %d %s, want 200 %s", status, strings.TrimSpace(body), want)
	}
	for target, want := range map[string]int{
		"/v1/flights/ZZ-999-2026-11-02/availability": http.StatusNotFound,   // ключ верный, рейса нет
		"/v1/flights/zz-999-2026-11-02/availability": http.StatusBadRequest, // до базы не дошло
	} {
		if status, body := acceptGet(t, s.addr, target); status != want || body != "" {
			t.Errorf("GET %s → %d %q, want %d без тела", target, status, body, want)
		}
	}
	if acceptConns(t, admin) == 0 {
		t.Error("run отвечает из базы, а соединений с application_name из ENGINE_DATABASE_URL нет: адрес базы взят не из getenv")
	}

	s.stop()
	s.waitStop(t)
	acceptNoConns(t, admin, "run вернулся")
}

// Без адреса базы run сразу возвращает ошибку и порт не открывает.
func TestAcceptanceNoDatabaseURL(t *testing.T) {
	var out strings.Builder
	done := make(chan error, 1)
	go func() {
		done <- run(context.Background(), acceptEnv(map[string]string{"ENGINE_ADDR": "127.0.0.1:0"}), &out)
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "ENGINE_DATABASE_URL") {
			t.Errorf("run без ENGINE_DATABASE_URL = %v, want ошибка, где названа переменная", err)
		}
		if out.Len() != 0 {
			t.Errorf("базы нет, а run напечатал %q", out.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ENGINE_DATABASE_URL пуст, а run не вернулся за 3 секунды")
	}
}

// База не отвечает: run узнаёт это до того, как откроет порт. Пароль в текст ошибки не попадает.
func TestAcceptanceDatabaseDown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := ln.Addr().String()
	_ = ln.Close() // на этом порту теперь никто не слушает
	const secret = "p12-not-a-real-password"
	dsn := "postgres://engine:" + secret + "@" + closed + "/engine?sslmode=disable&connect_timeout=2"
	var out strings.Builder
	done := make(chan error, 1)
	go func() {
		done <- run(context.Background(), acceptEnv(map[string]string{"ENGINE_ADDR": "127.0.0.1:0", "ENGINE_DATABASE_URL": dsn}), &out)
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("база не отвечает, а run вернул nil")
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("пароль попал в текст ошибки: %v", err)
		}
		if out.Len() != 0 {
			t.Errorf("база не отвечает, а run напечатал %q: порт открыт раньше проверки базы", out.String())
		}
	case <-time.After(8 * time.Second):
		t.Fatal("база не отвечает, а run не вернулся за 8 секунд: подключение без проверки или без предела")
	}
}

// Порт занят: run возвращает ошибку и закрывает пул, который успел открыть.
func TestAcceptanceBusyPort(t *testing.T) {
	admin, dsn := acceptDB(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	var out strings.Builder
	done := make(chan error, 1)
	go func() {
		done <- run(context.Background(), acceptEnv(map[string]string{"ENGINE_ADDR": ln.Addr().String(), "ENGINE_DATABASE_URL": dsn}), &out)
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("порт занят, а run вернул nil")
		}
		if out.Len() != 0 {
			t.Errorf("порт занят, а run напечатал %q", out.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("порт занят, а run не вернулся за 5 секунд")
	}
	acceptNoConns(t, admin, "порт занят и run вернул ошибку")
}

// main запускается отдельным процессом: базы нет → сообщение в stderr и код 1.
func TestAcceptanceMain(t *testing.T) {
	if os.Getenv("ACCEPT_MAIN") != "" { // это тот самый отдельный процесс
		main()
		os.Exit(0)
	}
	var stdout, stderr strings.Builder
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // не вышел сам — процесс убьют
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAcceptanceMain$")
	cmd.Env = append(os.Environ(), "ACCEPT_MAIN=1", "ENGINE_DATABASE_URL=", "ENGINE_ADDR=127.0.0.1:0")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("базы нет, а main не вышел за 5 секунд: stdout %q", stdout.String())
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Errorf("main без базы: %v, want код 1", err)
	}
	if !strings.HasPrefix(stderr.String(), "engine: ") || stdout.Len() != 0 {
		t.Errorf("main без базы: stdout %q, stderr %q, want stderr «engine: …»", stdout.String(), stderr.String())
	}
}

// Сигнал приходит самому процессу теста, в момент печати строки listening.
// Если run его к этому времени не ловит, тест убит: «signal: interrupt» или «signal: terminated».
func TestAcceptanceSignal(t *testing.T) {
	_, dsn := acceptDB(t)
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		done := make(chan error, 1)
		getenv := acceptEnv(map[string]string{"ENGINE_ADDR": "127.0.0.1:0", "ENGINE_DATABASE_URL": dsn})
		go func() { done <- run(context.Background(), getenv, acceptKill(sig)) }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%s: run = %v, want nil: остановка по сигналу — не ошибка", sig, err)
			}
		case <-time.After(7 * time.Second):
			t.Fatalf("%s: run не остановился за 7 секунд", sig)
		}
	}
}

// acceptKill шлёт сигнал прямо из печати: ловить его нужно раньше.
type acceptKill syscall.Signal

func (k acceptKill) Write(p []byte) (int, error) {
	if err := syscall.Kill(syscall.Getpid(), syscall.Signal(k)); err != nil {
		return 0, err
	}
	time.Sleep(50 * time.Millisecond)
	return len(p), nil
}

func TestAcceptanceTimeouts(t *testing.T) {
	srv := newServer(http.NotFoundHandler())
	if srv.ReadHeaderTimeout < time.Second || srv.ReadHeaderTimeout > 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %s, want от 1s до 10s", srv.ReadHeaderTimeout)
	}
	if srv.ReadTimeout < time.Second || srv.ReadTimeout > 30*time.Second {
		t.Errorf("ReadTimeout = %s, want от 1s до 30s", srv.ReadTimeout)
	}
	if srv.WriteTimeout <= 1500*time.Millisecond || srv.WriteTimeout > 30*time.Second {
		t.Errorf("WriteTimeout = %s, want больше 1.5s (столько ждём базу) и не больше 30s", srv.WriteTimeout)
	}
	if srv.IdleTimeout < time.Second || srv.IdleTimeout > 5*time.Minute {
		t.Errorf("IdleTimeout = %s, want от 1s до 5m", srv.IdleTimeout)
	}
	if srv.Handler == nil {
		t.Error("Handler пуст: сервер взял бы http.DefaultServeMux")
	}
}

func TestAcceptanceGraceful(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	inside, release := make(chan struct{}), make(chan struct{})
	srv := newServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(inside)
		<-release // запрос в работе
		if err := r.Context().Err(); err != nil {
			_, _ = fmt.Fprintf(w, "контекст запроса отменён: %v, ", err)
		}
		_, _ = fmt.Fprint(w, "done")
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, srv, ln) }()

	answer := make(chan string, 1)
	go func() {
		res, err := acceptClient.Get("http://" + ln.Addr().String())
		if err != nil {
			answer <- "ошибка: " + err.Error()
			return
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		answer <- fmt.Sprintf("%d %s", res.StatusCode, body)
	}()
	select {
	case <-inside:
	case got := <-answer:
		t.Fatalf("запрос не дошёл до обработчика: %s", got)
	case <-time.After(3 * time.Second):
		t.Fatal("за 3 секунды запрос не дошёл до обработчика")
	}
	cancel() // остановка, пока запрос в работе

	early := false
	select {
	case err := <-done:
		early = true
		t.Errorf("serve вернулся (%v) раньше, чем закончился начатый запрос", err)
	case <-time.After(300 * time.Millisecond):
	}
	if conn, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second); err == nil {
		_ = conn.Close()
		t.Error("сервер останавливается, а новые соединения принимает")
	}
	close(release)
	if got := <-answer; got != "200 done" {
		t.Errorf("начатый запрос получил %q, want «200 done»", got)
	}
	if early {
		return
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve: %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Error("запрос закончился, а serve не вернулся")
	}
}

func TestAcceptanceServeError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = ln.Close() // сервер упадёт сразу, без сигнала
	done := make(chan error, 1)
	go func() { done <- serve(context.Background(), newServer(http.NotFoundHandler()), ln) }()
	select {
	case err := <-done:
		if err == nil || errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve = %v, want ошибка сервера", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("сервер упал, а serve ждёт сигнала")
	}
}

// Запрос завис навсегда: serve ждёт его не дольше 5 секунд. Время внутри synctest — ненастоящее.
func TestAcceptanceStuckRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ln := newAcceptListener()
		inside, release := make(chan struct{}), make(chan struct{})
		srv := newServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			close(inside)
			<-release
		}))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- serve(ctx, srv, ln) }()

		c := ln.dial()
		go func() { _, _ = io.WriteString(c, "GET / HTTP/1.1\r\nHost: x\r\n\r\n") }()
		<-inside
		start := time.Now()
		cancel()
		select {
		case err := <-done:
			if err == nil {
				t.Error("запрос не закончился, а serve вернул nil")
			}
			if d := time.Since(start); d < time.Second || d > 5*time.Second {
				t.Errorf("serve ждал %s, want от 1 до 5 секунд", d)
			}
		case <-time.After(time.Minute):
			t.Error("запрос завис, и serve ждёт его без предела")
		}
		close(release)
		_ = c.Close()
		_ = srv.Close()
		time.Sleep(time.Minute) // дать горутинам сервера закончить
	})
}

// acceptListener — сеть в памяти: без неё synctest не промотает время.
type acceptListener struct {
	conns  chan net.Conn
	closed chan struct{}
}

func newAcceptListener() *acceptListener {
	return &acceptListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *acceptListener) dial() net.Conn {
	a, b := net.Pipe()
	l.conns <- b
	return a
}

func (l *acceptListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *acceptListener) Close() error {
	select {
	case <-l.closed:
	default:
		close(l.closed)
	}
	return nil
}

func (l *acceptListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }
