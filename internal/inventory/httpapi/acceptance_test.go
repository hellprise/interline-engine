// Приёмочный тест тикета Go P1.2, часть 2: обработчик availability без сети и без базы.
//
// Скопируй файл в interline-engine/internal/inventory/httpapi/. Не меняй его.
// Запуск: go test ./internal/inventory/httpapi -run Acceptance -race -count=1 -v
package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hellprise/interline-engine/internal/inventory"
	"github.com/hellprise/interline-engine/internal/inventory/httpapi"
)

// Контракт: сигнатура New.
var _ func(inventory.Repository) http.Handler = httpapi.New

const acceptKey = "V8-220-2026-11-02"

// acceptRepo — подставной репозиторий: FlightSeats отвечает тем, что задано.
type acceptRepo struct {
	asked int                         // сколько раз спросили
	key   string                      // какой ключ пришёл
	fn    func(context.Context) error // что репозиторий делает до ответа
	seats []inventory.CabinSeats
}

func (p *acceptRepo) FlightSeats(ctx context.Context, flightKey string) ([]inventory.CabinSeats, error) {
	p.asked++
	p.key = flightKey
	if p.fn != nil {
		if err := p.fn(ctx); err != nil {
			return nil, err
		}
	}
	return p.seats, nil
}

func (p *acceptRepo) Hold(context.Context, string, string, int) error {
	return errors.New("Hold в availability не нужен")
}

// acceptSeats — три класса по алфавиту, как их отдаёт репозиторий.
func acceptSeats() []inventory.CabinSeats {
	return []inventory.CabinSeats{
		{Cabin: "business", Total: 20, Held: 0},
		{Cabin: "economy", Total: 150, Held: 148},
		{Cabin: "first", Total: 4, Held: 4},
	}
}

func acceptTarget(key string) string { return "/v1/flights/" + key + "/availability" }

// acceptDo выполняет запрос через обработчик.
func acceptDo(h http.Handler, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

// acceptLog перехватывает лог на время теста: и slog, и log.
func acceptLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old, w, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() {
		slog.SetDefault(old)
		log.SetOutput(w) // SetDefault увёл и обычный log: вернуть его сам не умеет
		log.SetFlags(flags)
	})
	return &buf
}

// acceptJSON сверяет статус 200, Content-Type и тело.
func acceptJSON(t *testing.T, rec *httptest.ResponseRecorder, want string) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("статус %d, want 200, тело %q", rec.Code, rec.Body.String())
	}
	header := rec.Result().Header.Get("Content-Type") // снимок на момент первой записи тела
	if ct, _, _ := mime.ParseMediaType(header); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", header)
	}
	var got, exp any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("тело — не JSON: %v, %q", err, rec.Body.String())
	}
	if err := json.Unmarshal([]byte(want), &exp); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, exp) {
		t.Errorf("тело %s, want %s", strings.TrimSpace(rec.Body.String()), want)
	}
}

// acceptEmpty сверяет статус ошибки и пустое тело: в спеке у ошибок тела нет.
func acceptEmpty(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	if rec.Code != status {
		t.Errorf("статус %d, want %d", rec.Code, status)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("у ошибки тела нет, а пришло %q", rec.Body.String())
	}
}

func TestAcceptanceAvailability(t *testing.T) {
	cases := []struct {
		name  string
		seats []inventory.CabinSeats
		want  string
	}{
		{"three cabins, available = total - held", acceptSeats(),
			`{"flightKey":"V8-220-2026-11-02","cabins":[{"cabin":"business","available":20},{"cabin":"economy","available":2},{"cabin":"first","available":0}]}`},
		{"nil slice is an empty list, not null", nil, `{"flightKey":"V8-220-2026-11-02","cabins":[]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &acceptRepo{seats: tc.seats}
			acceptJSON(t, acceptDo(httpapi.New(repo), http.MethodGet, acceptTarget(acceptKey)), tc.want)
			if repo.key != acceptKey {
				t.Errorf("репозиторий получил ключ %q, want %q", repo.key, acceptKey)
			}
		})
	}
	// Ключ проверяют pattern из спеки, как в core. Календарь — нет: 31 февраля pattern пропускает.
	for _, key := range []string{"V8-1-2026-01-01", "ZZ-9999-2026-12-31", "9Z-220-2026-02-31"} {
		t.Run("key "+key, func(t *testing.T) {
			acceptJSON(t, acceptDo(httpapi.New(&acceptRepo{}), http.MethodGet, acceptTarget(key)), `{"flightKey":"`+key+`","cabins":[]}`)
		})
	}
}

// Неверный ключ: 400 без тела, в репозиторий не ходили.
func TestAcceptanceBadKey(t *testing.T) {
	for _, key := range []string{
		"v8-220-2026-11-02",      // авиакомпания строчными
		"V-220-2026-11-02",       // код из одного знака
		"VVV-220-2026-11-02",     // код из трёх знаков
		"V8-0-2026-11-02",        // номер 0
		"V8-0220-2026-11-02",     // ведущий ноль
		"V8-12345-2026-11-02",    // номер из пяти цифр
		"V8-220-2026-13-02",      // месяц 13
		"V8-220-2026-00-02",      // месяц 00
		"V8-220-2026-11-32",      // день 32
		"V8-220-2026-11-2",       // день из одной цифры
		"V8-220-26-11-02",        // год из двух цифр
		"V8220-2026-11-02",       // нет дефиса
		"V8-220-2026-11-02x",     // лишнее в конце
		"xV8-220-2026-11-02",     // лишнее в начале
		"V8-220-2026-11-02%0A",   // перевод строки в конце
		"%20V8-220-2026-11-02",   // пробел в начале
		"%D0%928-220-2026-11-02", // В — кириллица
	} {
		t.Run(key, func(t *testing.T) {
			repo := &acceptRepo{}
			acceptEmpty(t, acceptDo(httpapi.New(repo), http.MethodGet, acceptTarget(key)), http.StatusBadRequest)
			if repo.asked != 0 {
				t.Errorf("репозиторий спросили %d раз, а ключ неверный", repo.asked)
			}
		})
	}
}

func TestAcceptanceNotFound(t *testing.T) {
	for _, err := range []error{inventory.ErrFlightNotFound, fmt.Errorf("flight seats ZZ-999-2026-11-02: %w", inventory.ErrFlightNotFound)} {
		t.Run(err.Error(), func(t *testing.T) {
			log := acceptLog(t)
			repo := &acceptRepo{fn: func(context.Context) error { return err }}
			acceptEmpty(t, acceptDo(httpapi.New(repo), http.MethodGet, acceptTarget("ZZ-999-2026-11-02")), http.StatusNotFound)
			if strings.Contains(log.String(), "ERROR") {
				t.Errorf("404 — не сбой сервера, а в логе ERROR: %s", log)
			}
		})
	}
}

func TestAcceptanceInternalError(t *testing.T) {
	log := acceptLog(t)
	repo := &acceptRepo{fn: func(context.Context) error { return errors.New("database is down") }}
	acceptEmpty(t, acceptDo(httpapi.New(repo), http.MethodGet, acceptTarget(acceptKey)), http.StatusInternalServerError)
	if !strings.Contains(log.String(), "database is down") {
		t.Errorf("текст ошибки не попал в лог, лог: %q", log.String())
	}
	// Отменился сам репозиторий, а клиент на месте: это сбой, и клиент ждёт ответа.
	repo = &acceptRepo{fn: func(context.Context) error { return fmt.Errorf("pool: %w", context.Canceled) }}
	acceptEmpty(t, acceptDo(httpapi.New(repo), http.MethodGet, acceptTarget(acceptKey)), http.StatusInternalServerError)
}

// База зависла: обработчик ждёт её больше 900 мс, но не дольше 1,5 с — core ждёт 2 с. Время в synctest ненастоящее.
func TestAcceptanceTimeout(t *testing.T) {
	log := acceptLog(t)
	synctest.Test(t, func(t *testing.T) {
		hung := &acceptRepo{fn: func(ctx context.Context) error {
			<-ctx.Done() // висит, пока не отменят контекст
			return fmt.Errorf("query: %w", ctx.Err())
		}}
		start := time.Now()
		acceptEmpty(t, acceptDo(httpapi.New(hung), http.MethodGet, acceptTarget(acceptKey)), http.StatusGatewayTimeout)
		if d := time.Since(start); d <= 900*time.Millisecond || d > 1500*time.Millisecond {
			t.Errorf("ждали базу %s, want больше 900ms и не больше 1.5s: core ждёт 2s", d)
		}
		if log.Len() == 0 {
			t.Error("504 — сбой базы, а в логе ни строки")
		}
		slow := &acceptRepo{fn: func(ctx context.Context) error {
			select {
			case <-time.After(900 * time.Millisecond): // медленно, но в срок
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}}
		if rec := acceptDo(httpapi.New(slow), http.MethodGet, acceptTarget(acceptKey)); rec.Code != http.StatusOK {
			t.Errorf("база ответила за 900 мс, а статус %d, want 200", rec.Code)
		}
	})
}

// Клиент ушёл, пока ждали базу: отмена доходит до репозитория, ответа и строки в логе нет.
func TestAcceptanceClientGone(t *testing.T) {
	type key struct{}
	log := acceptLog(t)
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), key{}, "from request"))
	repo := &acceptRepo{fn: func(ctx context.Context) error {
		if ctx.Value(key{}) != "from request" {
			t.Error("репозиторий получил не контекст запроса")
			return nil
		}
		cancel() // клиент закрыл соединение, пока шёл запрос в базу
		<-ctx.Done()
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Errorf("до репозитория дошло %v, want context.Canceled: отмена клиента потерялась", ctx.Err())
		}
		return errors.New("conn closed") // pgx может вернуть что угодно
	}}
	rec := httptest.NewRecorder()
	httpapi.New(repo).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, acceptTarget(acceptKey), nil).WithContext(ctx))
	cancel()
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 { // 200 рекордер ставит сам, если ничего не писали
		t.Errorf("клиент ушёл, а обработчик ответил %d %q", rec.Code, rec.Body.String())
	}
	if log.Len() != 0 {
		t.Errorf("клиент ушёл — это не сбой, а в логе: %s", log)
	}
}

func TestAcceptanceRoutes(t *testing.T) {
	h := httpapi.New(&acceptRepo{})
	rec := acceptDo(h, http.MethodPost, acceptTarget(acceptKey))
	if rec.Code != http.StatusMethodNotAllowed || !strings.Contains(rec.Header().Get("Allow"), "GET") {
		t.Errorf("POST → %d, Allow %q, want 405 и GET", rec.Code, rec.Header().Get("Allow"))
	}
	for _, target := range []string{"/", "/v1/flights", "/v1/flights/" + acceptKey, acceptTarget(acceptKey) + "/", "/v1/flights/" + acceptKey + "/seats"} {
		if rec := acceptDo(h, http.MethodGet, target); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s → %d, want 404", target, rec.Code)
		}
	}
}

// statelessRepo ничего не меняет: под -race гонку покажет только сам обработчик.
type statelessRepo struct{}

func (statelessRepo) FlightSeats(context.Context, string) ([]inventory.CabinSeats, error) {
	return acceptSeats(), nil
}

func (statelessRepo) Hold(context.Context, string, string, int) error { return nil }

// Запросы идут параллельно: общее изменяемое состояние даст DATA RACE.
func TestAcceptanceParallel(t *testing.T) {
	h := httpapi.New(statelessRepo{})
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() { acceptDo(h, http.MethodGet, acceptTarget(acceptKey)) })
	}
	wg.Wait()
}

// Домен не меняется: про HTTP и JSON он не знает.
func TestAcceptanceDomain(t *testing.T) {
	src, err := os.ReadFile("../inventory.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`"net/http"`, `"encoding/json"`, `json:"`} {
		if bytes.Contains(src, []byte(bad)) {
			t.Errorf("в домене inventory.go нашлось %s: теги и статусы живут в httpapi", bad)
		}
	}
}
