package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"listingboard/internal/board"
)

func TestStartMarksTheJobSuccessful(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := signUp(t, srv, "ada@example.com")
	job := createSheet(t, srv, cookie, "Market loft", "10 Market Street")
	uploadFile(t, srv, cookie, job.ID, "brochure.pdf", []byte("%PDF-1.4\n"), "application/pdf")

	res := call(srv, http.MethodPost, "/api/jobs/"+job.ID+"/start", cookie, nil, "")
	if res.Code != http.StatusOK {
		t.Fatalf("status %d: %s", res.Code, res.Body.String())
	}
	got := decodeJob(t, res)
	if got.Status != "running" {
		t.Fatalf("status %s, want running", got.Status)
	}
	if got.RunID == "" {
		t.Fatal("runId is empty")
	}
	if got.Error != "" {
		t.Fatalf("error %q, want empty", got.Error)
	}
	assertChecklist(t, got, "pending", "pending", "pending")

	stored := decodeJob(t, call(srv, http.MethodGet, "/api/jobs/"+job.ID, cookie, nil, ""))
	if stored.Status != "running" || stored.RunID != got.RunID {
		t.Fatalf("stored sheet is %s with runId %q, want running with %q", stored.Status, stored.RunID, got.RunID)
	}
	assertChecklist(t, stored, "pending", "pending", "pending")
}

func TestUploadKeepsTheClientFilename(t *testing.T) {
	srv, dir := newTestServer(t)
	cookie := signUp(t, srv, "ada@example.com")
	userID := whoAmI(t, srv, cookie)
	job := createSheet(t, srv, cookie, "Market loft", "10 Market Street")
	content := []byte("%PDF-1.4\n")
	got := uploadFile(t, srv, cookie, job.ID, "brochure.pdf", content, "application/pdf")

	if got.Filename != "brochure.pdf" {
		t.Fatalf("filename %q, want brochure.pdf", got.Filename)
	}
	path := filepath.Join(dir, userID, job.ID, "body")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("brochure was not stored at %s: %v", path, err)
	}
	if !bytes.Equal(data, content) {
		t.Fatalf("stored %q, want %q", data, content)
	}
	assertOnlyBodies(t, dir)
}

func TestListHidesOtherUsersJobs(t *testing.T) {
	srv, _ := newTestServer(t)
	ada := signUp(t, srv, "ada@example.com")
	grace := signUp(t, srv, "grace@example.com")
	job := createSheet(t, srv, ada, "Market loft", "10 Market Street")

	res := call(srv, http.MethodGet, "/api/jobs", grace, nil, "")
	if res.Code != http.StatusOK {
		t.Fatalf("status %d: %s", res.Code, res.Body.String())
	}
	var jobs []board.Job
	if err := json.Unmarshal(res.Body.Bytes(), &jobs); err != nil {
		t.Fatal(err)
	}
	for _, item := range jobs {
		if item.ID == job.ID {
			t.Fatal("another account can see this sheet in the list")
		}
	}
}

func TestStartRequiresASession(t *testing.T) {
	srv, _ := newTestServer(t)
	res := call(srv, http.MethodPost, "/api/jobs/"+board.NewID()+"/start", "", nil, "")
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", res.Code)
	}
}

func TestStartTwiceKeepsTheRunID(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := signUp(t, srv, "ada@example.com")
	job := readySheet(t, srv, cookie, "Market loft")

	first := decodeJob(t, call(srv, http.MethodPost, "/api/jobs/"+job.ID+"/start", cookie, nil, ""))
	res := call(srv, http.MethodPost, "/api/jobs/"+job.ID+"/start", cookie, nil, "")
	if res.Code != http.StatusOK {
		t.Fatalf("status %d: %s", res.Code, res.Body.String())
	}
	second := decodeJob(t, res)
	if second.Status != "running" || second.RunID != first.RunID {
		t.Fatalf("second start gave %s with runId %q, want running with %q", second.Status, second.RunID, first.RunID)
	}
}

func TestConcurrentStartsChooseOneRunID(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := signUp(t, srv, "ada@example.com")
	job := readySheet(t, srv, cookie, "Market loft")

	results := make([]*httptest.ResponseRecorder, 8)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = call(srv, http.MethodPost, "/api/jobs/"+job.ID+"/start", cookie, nil, "")
		}(i)
	}
	wg.Wait()
	stored := decodeJob(t, call(srv, http.MethodGet, "/api/jobs/"+job.ID, cookie, nil, ""))
	for _, res := range results {
		if res.Code != http.StatusOK {
			t.Fatalf("status %d: %s", res.Code, res.Body.String())
		}
		if got := decodeJob(t, res); got.RunID != stored.RunID {
			t.Fatalf("a start returned runId %q, stored is %q", got.RunID, stored.RunID)
		}
	}
}

func TestStartWhileAnotherSheetRunsIsAConflict(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := signUp(t, srv, "ada@example.com")
	first := readySheet(t, srv, cookie, "Market loft")
	second := readySheet(t, srv, cookie, "Harbour flat")

	if res := call(srv, http.MethodPost, "/api/jobs/"+first.ID+"/start", cookie, nil, ""); res.Code != http.StatusOK {
		t.Fatalf("first start %d: %s", res.Code, res.Body.String())
	}
	res := call(srv, http.MethodPost, "/api/jobs/"+second.ID+"/start", cookie, nil, "")
	if res.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409: %s", res.Code, res.Body.String())
	}
	assertErrorBody(t, res)
	if got := decodeJob(t, call(srv, http.MethodGet, "/api/jobs/"+second.ID, cookie, nil, "")); got.Status != "draft" || got.RunID != "" {
		t.Fatalf("second sheet is %s with runId %q, want an untouched draft", got.Status, got.RunID)
	}

	grace := signUp(t, srv, "grace@example.com")
	other := readySheet(t, srv, grace, "Grace loft")
	if res := call(srv, http.MethodPost, "/api/jobs/"+other.ID+"/start", grace, nil, ""); res.Code != http.StatusOK {
		t.Fatalf("other account start %d: %s", res.Code, res.Body.String())
	}
}

func TestConcurrentStartsOfTwoSheetsRunOnlyOne(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := signUp(t, srv, "ada@example.com")
	sheets := []board.Job{readySheet(t, srv, cookie, "Market loft"), readySheet(t, srv, cookie, "Harbour flat")}

	codes := make([]int, len(sheets))
	var wg sync.WaitGroup
	for i, job := range sheets {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			codes[i] = call(srv, http.MethodPost, "/api/jobs/"+id+"/start", cookie, nil, "").Code
		}(i, job.ID)
	}
	wg.Wait()
	ok, conflict := 0, 0
	for _, code := range codes {
		switch code {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
			conflict++
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatalf("codes %v, want one 200 and one 409", codes)
	}
}

func TestStartWithoutABrochure(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := signUp(t, srv, "ada@example.com")
	job := createSheet(t, srv, cookie, "Market loft", "10 Market Street")

	res := call(srv, http.MethodPost, "/api/jobs/"+job.ID+"/start", cookie, nil, "")
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", res.Code)
	}
	if msg := errorMessage(t, res); msg != "Attach a brochure first" {
		t.Fatalf("error %q", msg)
	}
}

func TestStartLeavesAFailedSheetFailed(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := signUp(t, srv, "ada@example.com")
	job := readySheet(t, srv, cookie, "Market loft")
	started := decodeJob(t, call(srv, http.MethodPost, "/api/jobs/"+job.ID+"/start", cookie, nil, ""))

	st := srv.store.(*mem)
	failed, _ := st.Job(context.Background(), job.ID)
	failed.Status = "failed"
	failed.Error = "Brochure is missing"
	if err := st.UpdateJob(context.Background(), failed); err != nil {
		t.Fatal(err)
	}

	res := call(srv, http.MethodPost, "/api/jobs/"+job.ID+"/start", cookie, nil, "")
	if res.Code != http.StatusOK {
		t.Fatalf("status %d: %s", res.Code, res.Body.String())
	}
	got := decodeJob(t, res)
	if got.Status != "failed" || got.Error != "Brochure is missing" || got.RunID != started.RunID {
		t.Fatalf("got %s / %q / %q, want the failed sheet unchanged", got.Status, got.Error, got.RunID)
	}
}

func TestAnotherAccountsSheetIsNotFound(t *testing.T) {
	srv, _ := newTestServer(t)
	ada := signUp(t, srv, "ada@example.com")
	grace := signUp(t, srv, "grace@example.com")
	job := readySheet(t, srv, ada, "Market loft")
	draft := createSheet(t, srv, ada, "Harbour flat", "2 Harbour Road")

	checks := []struct {
		method, path string
		body         func() (io.Reader, string)
	}{
		{http.MethodGet, "/api/jobs/" + job.ID, nil},
		{http.MethodGet, "/api/jobs/" + job.ID + "/file", nil},
		{http.MethodPost, "/api/jobs/" + job.ID + "/start", nil},
		{http.MethodPost, "/api/jobs/" + draft.ID + "/file", func() (io.Reader, string) {
			return multipartBody(t, "brochure.txt", []byte("hello"), "text/plain")
		}},
		{http.MethodGet, "/api/jobs/" + board.NewID(), nil},
	}
	for _, check := range checks {
		var body io.Reader
		var contentType string
		if check.body != nil {
			body, contentType = check.body()
		}
		res := call(srv, check.method, check.path, grace, body, contentType)
		if res.Code != http.StatusNotFound {
			t.Errorf("%s %s: status %d, want 404", check.method, check.path, res.Code)
		}
		assertErrorBody(t, res)
	}
	if got := decodeJob(t, call(srv, http.MethodGet, "/api/jobs/"+job.ID, ada, nil, "")); got.Status != "draft" {
		t.Fatalf("owner's sheet is %s, want draft", got.Status)
	}
	if got := decodeJob(t, call(srv, http.MethodGet, "/api/jobs/"+draft.ID, ada, nil, "")); got.Filename != "" {
		t.Fatalf("another account attached %q", got.Filename)
	}
}

func TestUploadSizeLimit(t *testing.T) {
	srv, dir := newTestServer(t)
	cookie := signUp(t, srv, "ada@example.com")
	userID := whoAmI(t, srv, cookie)

	big := createSheet(t, srv, cookie, "Market loft", "10 Market Street")
	body, contentType := multipartBody(t, "big.txt", bytes.Repeat([]byte("a"), 1<<20+1), "text/plain")
	res := call(srv, http.MethodPost, "/api/jobs/"+big.ID+"/file", cookie, body, contentType)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", res.Code)
	}
	assertErrorBody(t, res)
	if _, err := os.Stat(filepath.Join(dir, userID, big.ID, "body")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an oversized brochure was left on disk: %v", err)
	}
	if got := decodeJob(t, call(srv, http.MethodGet, "/api/jobs/"+big.ID, cookie, nil, "")); got.Filename != "" {
		t.Fatalf("filename %q, want empty", got.Filename)
	}

	exact := createSheet(t, srv, cookie, "Harbour flat", "2 Harbour Road")
	uploadFile(t, srv, cookie, exact.ID, "exact.txt", bytes.Repeat([]byte("a"), 1<<20), "text/plain")
}

func TestUploadDecidesTheTypeFromTheBytes(t *testing.T) {
	cases := []struct {
		name, filename, contentType string
		data                        []byte
		want                        int
	}{
		{"pdf named as text", "notes.txt", "text/plain", []byte("%PDF-1.7\x00\xff binary"), http.StatusOK},
		{"text named as pdf", "brochure.pdf", "application/pdf", []byte("Two bedrooms, één balkon."), http.StatusOK},
		{"text with no extension", "brochure", "application/octet-stream", []byte("plain"), http.StatusOK},
		{"png named as pdf", "brochure.pdf", "application/pdf", []byte("\x89PNG\r\n\x1a\n"), http.StatusBadRequest},
		{"empty", "brochure.txt", "text/plain", []byte{}, http.StatusBadRequest},
		{"text with a NUL byte", "brochure.txt", "text/plain", []byte("abc\x00def"), http.StatusBadRequest},
		{"invalid UTF-8", "brochure.txt", "text/plain", []byte("caf\xe9"), http.StatusBadRequest},
		{"almost a pdf", "brochure.pdf", "application/pdf", []byte("%PDF"), http.StatusOK},
	}
	srv, _ := newTestServer(t)
	cookie := signUp(t, srv, "ada@example.com")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job := createSheet(t, srv, cookie, "Market loft", "10 Market Street")
			body, contentType := multipartBody(t, tc.filename, tc.data, tc.contentType)
			res := call(srv, http.MethodPost, "/api/jobs/"+job.ID+"/file", cookie, body, contentType)
			if res.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", res.Code, tc.want, res.Body.String())
			}
		})
	}
}

func TestSecondUploadIsRejected(t *testing.T) {
	srv, dir := newTestServer(t)
	cookie := signUp(t, srv, "ada@example.com")
	userID := whoAmI(t, srv, cookie)
	job := createSheet(t, srv, cookie, "Market loft", "10 Market Street")
	uploadFile(t, srv, cookie, job.ID, "first.txt", []byte("first"), "text/plain")

	body, contentType := multipartBody(t, "second.txt", []byte("second"), "text/plain")
	res := call(srv, http.MethodPost, "/api/jobs/"+job.ID+"/file", cookie, body, contentType)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", res.Code)
	}
	data, err := os.ReadFile(filepath.Join(dir, userID, job.ID, "body"))
	if err != nil || string(data) != "first" {
		t.Fatalf("stored %q (%v), want the first brochure", data, err)
	}
	if got := decodeJob(t, call(srv, http.MethodGet, "/api/jobs/"+job.ID, cookie, nil, "")); got.Filename != "first.txt" {
		t.Fatalf("filename %q, want first.txt", got.Filename)
	}
}

func TestUploadNameCannotLeaveTheSheetDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "data", "nested")
	srv := New(newMem(), dir, "")
	cookie := signUp(t, srv, "ada@example.com")
	userID := whoAmI(t, srv, cookie)
	job := createSheet(t, srv, cookie, "Market loft", "10 Market Street")

	got := uploadFile(t, srv, cookie, job.ID, "../../escaped.txt", []byte("escaped"), "text/plain")
	if got.Filename != "../../escaped.txt" {
		t.Fatalf("filename %q, want the original name", got.Filename)
	}
	if _, err := os.Stat(filepath.Join(dir, userID, job.ID, "body")); err != nil {
		t.Fatalf("brochure was not stored as body: %v", err)
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == "escaped.txt" {
			t.Errorf("file created at %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertOnlyBodies(t, dir)
}

func TestDownloadReturnsTheBrochureBytes(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := signUp(t, srv, "ada@example.com")
	job := createSheet(t, srv, cookie, "Market loft", "10 Market Street")
	content := []byte("%PDF-1.4\nbrochure")
	uploadFile(t, srv, cookie, job.ID, "../loft.txt", content, "text/plain")

	res := call(srv, http.MethodGet, "/api/jobs/"+job.ID+"/file", cookie, nil, "")
	if res.Code != http.StatusOK {
		t.Fatalf("status %d: %s", res.Code, res.Body.String())
	}
	if !bytes.Equal(res.Body.Bytes(), content) {
		t.Fatalf("body %q, want %q", res.Body.Bytes(), content)
	}
	if ct := res.Header().Get("Content-Type"); ct != "application/pdf" {
		t.Fatalf("content type %q, want application/pdf from the bytes", ct)
	}
	if cd := res.Header().Get("Content-Disposition"); !strings.Contains(cd, "loft.txt") || strings.Contains(cd, "..") {
		t.Fatalf("content disposition %q", cd)
	}
}

func TestSheetJSONMatchesTheSpec(t *testing.T) {
	srv, _ := newTestServer(t)
	cookie := signUp(t, srv, "ada@example.com")
	res := call(srv, http.MethodPost, "/api/jobs", cookie, strings.NewReader(`{"title":"Market loft","address":"10 Market Street"}`), "application/json")
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(res.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	want := []string{"id", "title", "address", "status", "error", "runId", "filename", "checklist", "createdAt"}
	if len(raw) != len(want) {
		t.Fatalf("keys %v, want %v", keys(raw), want)
	}
	for _, key := range want {
		if _, ok := raw[key]; !ok {
			t.Fatalf("missing %q in %s", key, res.Body.String())
		}
	}
	job := decodeJob(t, res)
	if job.Status != "draft" {
		t.Fatalf("status %s, want draft", job.Status)
	}
	assertChecklist(t, job, "pending", "pending", "pending")
}

func newTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	return New(newMem(), dir, ""), dir
}

func signUp(t *testing.T, srv *Server, email string) string {
	t.Helper()
	body := strings.NewReader(`{"email":"` + email + `","password":"password123"}`)
	res := call(srv, http.MethodPost, "/api/register", "", body, "application/json")
	if res.Code != http.StatusCreated {
		t.Fatalf("register %d: %s", res.Code, res.Body.String())
	}
	for _, cookie := range res.Result().Cookies() {
		if cookie.Name == sessionCookie {
			return cookie.Value
		}
	}
	t.Fatal("register did not set a session")
	return ""
}

func createSheet(t *testing.T, srv *Server, cookie, title, address string) board.Job {
	t.Helper()
	body := strings.NewReader(`{"title":"` + title + `","address":"` + address + `"}`)
	res := call(srv, http.MethodPost, "/api/jobs", cookie, body, "application/json")
	if res.Code != http.StatusCreated {
		t.Fatalf("create %d: %s", res.Code, res.Body.String())
	}
	return decodeJob(t, res)
}

func uploadFile(t *testing.T, srv *Server, cookie, id, name string, data []byte, contentType string) board.Job {
	t.Helper()
	body, formType := multipartBody(t, name, data, contentType)
	res := call(srv, http.MethodPost, "/api/jobs/"+id+"/file", cookie, body, formType)
	if res.Code != http.StatusOK {
		t.Fatalf("upload %d: %s", res.Code, res.Body.String())
	}
	return decodeJob(t, res)
}

func multipartBody(t *testing.T, name string, data []byte, contentType string) (io.Reader, string) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, name))
	header.Set("Content-Type", contentType)
	part, err := writer.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, writer.FormDataContentType()
}

func readySheet(t *testing.T, srv *Server, cookie, title string) board.Job {
	t.Helper()
	job := createSheet(t, srv, cookie, title, "10 Market Street")
	return uploadFile(t, srv, cookie, job.ID, "brochure.txt", []byte("A loft."), "text/plain")
}

func whoAmI(t *testing.T, srv *Server, cookie string) string {
	t.Helper()
	res := call(srv, http.MethodGet, "/api/me", cookie, nil, "")
	var me account
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &me) != nil {
		t.Fatalf("me %d: %s", res.Code, res.Body.String())
	}
	return me.ID
}

func assertChecklist(t *testing.T, job board.Job, states ...string) {
	t.Helper()
	labels := []string{"Reading the brochure", "Checking the address", "Publishing the sheet"}
	if len(job.Checklist) != len(labels) {
		t.Fatalf("checklist %v", job.Checklist)
	}
	for i, step := range job.Checklist {
		if step.Label != labels[i] || step.State != states[i] {
			t.Fatalf("step %d is %q/%s, want %q/%s", i, step.Label, step.State, labels[i], states[i])
		}
	}
}

func assertOnlyBodies(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if parts := strings.Split(rel, string(filepath.Separator)); len(parts) != 3 || parts[2] != "body" {
			t.Errorf("unexpected file %s", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func errorMessage(t *testing.T, res *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]string
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body %q is not JSON: %v", res.Body.String(), err)
	}
	return body["error"]
}

func assertErrorBody(t *testing.T, res *httptest.ResponseRecorder) {
	t.Helper()
	if errorMessage(t, res) == "" {
		t.Fatalf("error body %q has no error", res.Body.String())
	}
}

func keys(m map[string]json.RawMessage) []string {
	var out []string
	for key := range m {
		out = append(out, key)
	}
	return out
}

func decodeJob(t *testing.T, res *httptest.ResponseRecorder) board.Job {
	t.Helper()
	var job board.Job
	if err := json.Unmarshal(res.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	return job
}

func call(srv *Server, method, path, cookie string, body io.Reader, contentType string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, body)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	return res
}

type mem struct {
	mu       sync.Mutex
	users    map[string]board.User
	byEmail  map[string]string
	sessions map[string]memSession
	jobs     map[string]board.Job
}

type memSession struct {
	userID  string
	expires time.Time
}

func newMem() *mem {
	return &mem{
		users:    map[string]board.User{},
		byEmail:  map[string]string{},
		sessions: map[string]memSession{},
		jobs:     map[string]board.Job{},
	}
}

func (m *mem) CreateUser(_ context.Context, email, passwordHash string) (board.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.byEmail[email]; ok {
		return board.User{}, board.ErrDuplicate
	}
	user := board.User{ID: board.NewID(), Email: email, PasswordHash: passwordHash}
	m.users[user.ID] = user
	m.byEmail[email] = user.ID
	return user, nil
}

func (m *mem) UserByEmail(_ context.Context, email string) (board.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.byEmail[email]
	if !ok {
		return board.User{}, board.ErrNotFound
	}
	return m.users[id], nil
}

func (m *mem) CreateSession(_ context.Context, userID, token string, expires time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[token] = memSession{userID: userID, expires: expires}
	return nil
}

func (m *mem) DeleteSession(_ context.Context, token string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, token)
	return nil
}

func (m *mem) UserByToken(_ context.Context, token string) (board.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session, ok := m.sessions[token]
	if !ok || time.Now().After(session.expires) {
		return board.User{}, board.ErrNotFound
	}
	user, ok := m.users[session.userID]
	if !ok {
		return board.User{}, board.ErrNotFound
	}
	return user, nil
}

func (m *mem) ListJobs(_ context.Context, userID string) ([]board.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var jobs []board.Job
	for _, job := range m.jobs {
		if job.UserID == userID {
			jobs = append(jobs, cloneJob(job))
		}
	}
	if jobs == nil {
		jobs = []board.Job{}
	}
	return jobs, nil
}

func (m *mem) CreateJob(_ context.Context, job board.Job) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs[job.ID] = cloneJob(job)
	return nil
}

func (m *mem) Job(_ context.Context, id string) (board.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[id]
	if !ok {
		return board.Job{}, board.ErrNotFound
	}
	return cloneJob(job), nil
}

func (m *mem) UpdateJob(_ context.Context, job board.Job) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	current, ok := m.jobs[job.ID]
	if !ok {
		return board.ErrNotFound
	}
	if current.RunID != "" && current.RunID != job.RunID {
		return board.ErrConflict
	}
	if job.Status == board.StatusRunning {
		for _, other := range m.jobs {
			if other.ID != job.ID && other.UserID == current.UserID && other.Status == board.StatusRunning {
				return board.ErrConflict
			}
		}
	}
	m.jobs[job.ID] = cloneJob(job)
	return nil
}

func cloneJob(job board.Job) board.Job {
	job.Checklist = append([]board.Step(nil), job.Checklist...)
	return job
}
