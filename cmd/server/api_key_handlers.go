package main

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"github.com/meshcore-analyzer/users"
)

// Requesting, approving and using API keys
// (docs/specs/2026-12-30-api-access-design.md, "API keys"). The routes exist
// only when apiAccess.mode is observe or enforce.

// A user can request maxAPIKeyRequests keys at once and one more every
// apiKeyRequestRefill/maxAPIKeyRequests. This is next to the cap on open
// requests in internal/users, where deleting a request makes room.
const (
	maxAPIKeyRequests   = 5
	apiKeyRequestRefill = 24 * time.Hour
)

// Days of usage in the answers, today included.
const (
	accountUsageDays = 7
	adminUsageDays   = 30
)

// maxAdminUnkeyed is how many clients without access an admin gets by name.
const maxAdminUnkeyed = 500

// maxAdminAccounts is how many accounts an admin gets, by most requests.
const maxAdminAccounts = 20

type termsJSON struct {
	Text string `json:"text"`
	Hash string `json:"hash"`
}

type apiKeyRequestBody struct {
	Name           string `json:"name"`
	URL            string `json:"url"`
	Purpose        string `json:"purpose"`
	ExpectedPerDay int    `json:"expectedPerDay"`
	AcceptTerms    bool   `json:"acceptTerms"`
	TermsHash      string `json:"termsHash"` // of the text the user saw
}

// apiKeyLimitsBody is what an admin sends to approve a key or change it.
type apiKeyLimitsBody struct {
	PerDay    int    `json:"perDay"`
	PerMinute int    `json:"perMinute"`
	Burst     int    `json:"burst"`
	LiveFeed  bool   `json:"liveFeed"`
	Note      string `json:"note"`
}

// apiKeyJSON never has the token or its hash.
type apiKeyJSON struct {
	ID             int64              `json:"id"`
	Name           string             `json:"name"`
	URL            string             `json:"url"`
	Purpose        string             `json:"purpose"`
	ExpectedPerDay int                `json:"expectedPerDay"`
	Status         users.APIKeyStatus `json:"status"`
	Note           string             `json:"note"`
	Prefix         string             `json:"prefix"`
	HasToken       bool               `json:"hasToken"`
	PerDay         int                `json:"perDay"`
	PerMinute      int                `json:"perMinute"`
	Burst          int                `json:"burst"`
	LiveFeed       bool               `json:"liveFeed"`
	CreatedAt      string             `json:"createdAt"`
	DecidedAt      *string            `json:"decidedAt"`
}

type apiUsageDayJSON struct {
	Day      string `json:"day"`
	Requests int64  `json:"requests"`
	Bytes    int64  `json:"bytes"`
	Refused  int64  `json:"refused"`
}

type accountAPIKeyJSON struct {
	apiKeyJSON
	Usage []apiUsageDayJSON `json:"usage"`
}

type accountAPIKeysJSON struct {
	Keys []accountAPIKeyJSON `json:"keys"`
}

type apiKeyTokenJSON struct {
	Token string     `json:"token"`
	Key   apiKeyJSON `json:"key"`
}

// adminAPIKeyJSON adds who asked and who decided; only admins see it.
type adminAPIKeyJSON struct {
	apiKeyJSON
	Owner    *auditUserRef `json:"owner"`
	Reviewer *auditUserRef `json:"reviewer"`
}

type adminKeyUsageJSON struct {
	KeyID int64 `json:"keyId"`
	apiUsageDayJSON
}

// adminAccountUsageJSON sums the use of one account over adminUsageDays.
type adminAccountUsageJSON struct {
	Account  auditUserRef `json:"account"`
	Requests int64        `json:"requests"`
	Bytes    int64        `json:"bytes"`
	Refused  int64        `json:"refused"`
	LastDay  string       `json:"lastDay"`
}

type visitorDayJSON struct {
	Day       string `json:"day"`
	Addresses int64  `json:"addresses"`
	Limited   int64  `json:"limited"`
	Refused   int64  `json:"refused"`
}

type unkeyedUsageJSON struct {
	Address   string `json:"address"`
	UserAgent string `json:"userAgent"`
	Requests  int64  `json:"requests"`
	Bytes     int64  `json:"bytes"`
}

// unkeyedOthersJSON sums the clients that are not in the list.
type unkeyedOthersJSON struct {
	Clients  int64 `json:"clients"`
	Requests int64 `json:"requests"`
	Bytes    int64 `json:"bytes"`
}

// codedError is an error that the page recognises by its code.
type codedError struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

const codeTermsChanged = "terms_changed"

type adminAPIAccessJSON struct {
	Mode          accessMode              `json:"mode"`
	Keys          []adminAPIKeyJSON       `json:"keys"`
	Usage         []adminKeyUsageJSON     `json:"usage"`
	Accounts      []adminAccountUsageJSON `json:"accounts"`
	VisitorDays   []visitorDayJSON        `json:"visitorDays"`
	Unkeyed       []unkeyedUsageJSON      `json:"unkeyed"`
	UnkeyedOthers unkeyedOthersJSON       `json:"unkeyedOthers"`
}

func (s *Server) registerAPIKeyRoutes(r *mux.Router) {
	r.HandleFunc("/api/terms", s.handleTerms).Methods("GET")
	r.HandleFunc("/api/account/api-keys", s.withUser(s.handleAPIKeyList)).Methods("GET")
	r.HandleFunc("/api/account/api-keys", s.withUser(s.handleAPIKeyRequest)).Methods("POST")
	r.HandleFunc("/api/account/api-keys/{id}/token", s.withUser(s.handleAPIKeyToken)).Methods("POST")
	r.HandleFunc("/api/account/api-keys/{id}", s.withUser(s.handleAPIKeyDelete)).Methods("DELETE")
	r.HandleFunc("/api/admin/api-access", s.withAdmin(s.handleAdminAPIAccess)).Methods("GET")
	r.HandleFunc("/api/admin/api-keys/{id}/approve", s.withAdmin(s.apiKeyLimitsHandler(apiKeyApprove))).Methods("POST")
	r.HandleFunc("/api/admin/api-keys/{id}", s.withAdmin(s.apiKeyLimitsHandler(apiKeyLimits))).Methods("PUT")
	r.HandleFunc("/api/admin/api-keys/{id}/reject", s.withAdmin(s.apiKeyEndHandler(apiKeyReject))).Methods("POST")
	r.HandleFunc("/api/admin/api-keys/{id}/revoke", s.withAdmin(s.apiKeyEndHandler(apiKeyRevoke))).Methods("POST")
}

// apiKeyDecision is what an admin did with a key; "apikey." plus it is the
// audit action.
type apiKeyDecision string

const (
	apiKeyApprove apiKeyDecision = "approve"
	apiKeyLimits  apiKeyDecision = "limits"
	apiKeyReject  apiKeyDecision = "reject"
	apiKeyRevoke  apiKeyDecision = "revoke"
)

func apiKeyToJSON(k *users.APIKey) apiKeyJSON {
	return apiKeyJSON{ID: k.ID, Name: k.Name, URL: k.URL, Purpose: k.Purpose, ExpectedPerDay: k.ExpectedPerDay,
		Status: k.Status, Note: k.Note, Prefix: k.Prefix, HasToken: k.TokenHash != "",
		PerDay: k.PerDay, PerMinute: k.PerMinute, Burst: k.Burst, LiveFeed: k.LiveFeed,
		CreatedAt: rfc3339(k.CreatedAt), DecidedAt: rfc3339Ptr(k.DecidedAt)}
}

func apiUsageToJSON(d users.APIUsageDelta) apiUsageDayJSON {
	return apiUsageDayJSON{Day: d.Day, Requests: d.Requests, Bytes: d.Bytes, Refused: d.Refused}
}

// splitUsage returns the rows of Store.APIUsageOfUser per key id, and those
// of the account.
func splitUsage(list []users.APIUsageDelta) (keys map[int64][]apiUsageDayJSON, account []apiUsageDayJSON) {
	keys, account = map[int64][]apiUsageDayJSON{}, []apiUsageDayJSON{}
	for _, d := range list {
		if d.Kind == "key" {
			keys[d.OwnerID] = append(keys[d.OwnerID], apiUsageToJSON(d))
		} else {
			account = append(account, apiUsageToJSON(d))
		}
	}
	return keys, account
}

// usageOrEmpty makes the JSON [] instead of null.
func usageOrEmpty(list []apiUsageDayJSON) []apiUsageDayJSON {
	if list == nil {
		return []apiUsageDayJSON{}
	}
	return list
}

func (s *Server) adminAPIKeyRows(list []users.APIKey) ([]adminAPIKeyJSON, error) {
	seen := map[int64]bool{}
	var ids []int64
	for i := range list {
		for _, id := range []*int64{&list[i].UserID, list[i].ReviewerID} {
			if id != nil && !seen[*id] {
				seen[*id] = true
				ids = append(ids, *id)
			}
		}
	}
	known, err := s.auth.st.UsersByID(ids)
	if err != nil {
		return nil, err
	}
	out := make([]adminAPIKeyJSON, 0, len(list))
	for i := range list {
		k := &list[i]
		out = append(out, adminAPIKeyJSON{apiKeyJSON: apiKeyToJSON(k),
			Owner: auditRef(&k.UserID, known), Reviewer: auditRef(k.ReviewerID, known)})
	}
	return out, nil
}

// unixLines turns the line ends of a Windows client into those the store takes.
func unixLines(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// firstUsageDay is the first of days UTC days that end today.
func (a *apiAccess) firstUsageDay(days int) string {
	return dayString(utcDay(a.now()) - int64(days) + 1)
}

// writeAPIKeyError answers a failed store call; unknown errors are logged
// and answered 500.
func writeAPIKeyError(w http.ResponseWriter, op string, err error) {
	if writeValidation(w, err) {
		return
	}
	switch {
	case errors.Is(err, users.ErrNotFound):
		writeError(w, http.StatusNotFound, "API key not found")
	case errors.Is(err, users.ErrAPIKeyPendingLimit):
		writeError(w, http.StatusConflict, "you have too many open requests; wait for a decision or delete one")
	case errors.Is(err, users.ErrAPIKeyActiveLimit):
		writeError(w, http.StatusConflict, "this user has the maximum number of active API keys; revoke one first")
	case errors.Is(err, users.ErrAPIKeyTransition):
		writeError(w, http.StatusConflict, "not possible in the API key's current state")
	default:
		log.Printf("[api-access] API key %s: %v", op, err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

// apiKeyID reads {id}; it answers 400 and returns false when it is invalid.
func apiKeyID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := parsePositiveID(mux.Vars(r)["id"], "API key id")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return 0, false
	}
	return id, true
}

func apiKeyAuditDetail(id int64) map[string]string {
	return map[string]string{"keyId": strconv.FormatInt(id, 10)}
}

func (s *Server) handleTerms(w http.ResponseWriter, _ *http.Request) {
	set := s.auth.access.set
	writeJSON(w, termsJSON{Text: set.terms, Hash: set.termsHash})
}

func (s *Server) handleAPIKeyList(w http.ResponseWriter, _ *http.Request, u *users.User, _ *users.Session) {
	a := s.auth
	list, err := a.st.APIKeysByUser(u.ID)
	if err != nil {
		writeAPIKeyError(w, "list", err)
		return
	}
	rows, err := a.st.APIUsageOfUser(u.ID, a.access.firstUsageDay(accountUsageDays))
	if err != nil {
		writeAPIKeyError(w, "usage", err)
		return
	}
	usage, _ := splitUsage(rows)
	out := accountAPIKeysJSON{Keys: make([]accountAPIKeyJSON, 0, len(list))}
	for i := range list {
		out.Keys = append(out.Keys, accountAPIKeyJSON{apiKeyJSON: apiKeyToJSON(&list[i]), Usage: usageOrEmpty(usage[list[i].ID])})
	}
	writeJSON(w, out)
}

func (s *Server) handleAPIKeyRequest(w http.ResponseWriter, r *http.Request, u *users.User, _ *users.Session) {
	var req apiKeyRequestBody
	if !decodeJSON(w, r, &req) {
		return
	}
	if !req.AcceptTerms {
		writeError(w, http.StatusBadRequest, "accept the terms to request an API key")
		return
	}
	a := s.auth
	switch req.TermsHash {
	case a.access.set.termsHash:
	case "":
		writeError(w, http.StatusBadRequest, "termsHash is required: the hash of the terms you accept")
		return
	default:
		writeJSONStatus(w, http.StatusConflict, codedError{Error: "the terms have changed; read the terms again and accept them", Code: codeTermsChanged})
		return
	}
	limitKey := "user:" + strconv.FormatInt(u.ID, 10)
	if ok, wait := a.access.keyRequests.take(limitKey); !ok {
		setRetryAfter(w, wait)
		writeError(w, http.StatusTooManyRequests, "too many API key requests; try again later")
		return
	}
	k, err := a.st.RequestAPIKey(u.ID, users.APIKeyRequest{Name: req.Name, URL: req.URL, Purpose: unixLines(req.Purpose),
		ExpectedPerDay: req.ExpectedPerDay, TermsHash: a.access.set.termsHash})
	if err != nil {
		a.access.keyRequests.refundN(limitKey, 1)
		writeAPIKeyError(w, "request", err)
		return
	}
	a.audit(idPtr(u.ID), "apikey.request", nil, apiKeyAuditDetail(k.ID))
	a.mailAPIKeyRequestAsync(*k, *u)
	writeJSONStatus(w, http.StatusCreated, apiKeyToJSON(k))
}

func (s *Server) handleAPIKeyToken(w http.ResponseWriter, r *http.Request, u *users.User, _ *users.Session) {
	id, ok := apiKeyID(w, r)
	if !ok {
		return
	}
	a := s.auth
	raw, k, err := a.st.IssueAPIKeyToken(u.ID, id)
	if err != nil {
		writeAPIKeyError(w, "token", err)
		return
	}
	a.access.keyChanged(id)
	a.audit(idPtr(u.ID), "apikey.token", nil, apiKeyAuditDetail(id))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, apiKeyTokenJSON{Token: raw, Key: apiKeyToJSON(k)})
}

func (s *Server) handleAPIKeyDelete(w http.ResponseWriter, r *http.Request, u *users.User, _ *users.Session) {
	id, ok := apiKeyID(w, r)
	if !ok {
		return
	}
	a := s.auth
	if err := a.st.DeleteAPIKey(u.ID, id); err != nil {
		writeAPIKeyError(w, "delete", err)
		return
	}
	a.access.keyChanged(id)
	a.audit(idPtr(u.ID), "apikey.delete", nil, apiKeyAuditDetail(id))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAdminAPIAccess(w http.ResponseWriter, _ *http.Request, _ *users.User, _ *users.Session) {
	out, err := s.adminAPIAccess()
	if err != nil {
		writeAPIKeyError(w, "overview", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, out)
}

func (s *Server) adminAccountUsage(since string) ([]adminAccountUsageJSON, error) {
	list, err := s.auth.st.TopAPIAccounts(since, maxAdminAccounts)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(list))
	for _, u := range list {
		ids = append(ids, u.UserID)
	}
	known, err := s.auth.st.UsersByID(ids)
	if err != nil {
		return nil, err
	}
	out := make([]adminAccountUsageJSON, 0, len(list))
	for _, u := range list {
		out = append(out, adminAccountUsageJSON{Account: *auditRef(&u.UserID, known), Requests: u.Requests,
			Bytes: u.Bytes, Refused: u.Refused, LastDay: u.LastDay})
	}
	return out, nil
}

func (s *Server) adminAPIAccess() (*adminAPIAccessJSON, error) {
	a := s.auth
	since := a.access.firstUsageDay(adminUsageDays)
	out := &adminAPIAccessJSON{Mode: a.access.set.mode, Usage: []adminKeyUsageJSON{},
		VisitorDays: []visitorDayJSON{}, Unkeyed: []unkeyedUsageJSON{}}
	keys, err := a.st.AllAPIKeys()
	if err != nil {
		return nil, err
	}
	if out.Keys, err = s.adminAPIKeyRows(keys); err != nil {
		return nil, err
	}
	usage, err := a.st.APIUsageSince("key", since)
	if err != nil {
		return nil, err
	}
	for _, d := range usage {
		out.Usage = append(out.Usage, adminKeyUsageJSON{KeyID: d.OwnerID, apiUsageDayJSON: apiUsageToJSON(d)})
	}
	if out.Accounts, err = s.adminAccountUsage(since); err != nil {
		return nil, err
	}
	days, err := a.st.APIVisitorDaysSince(since)
	if err != nil {
		return nil, err
	}
	for _, d := range days {
		out.VisitorDays = append(out.VisitorDays, visitorDayJSON{Day: d.Day, Addresses: d.Addresses, Limited: d.Limited, Refused: d.Refused})
	}
	unkeyed, others, err := a.st.APIUnkeyedSince(since, maxAdminUnkeyed)
	if err != nil {
		return nil, err
	}
	for _, d := range unkeyed {
		out.Unkeyed = append(out.Unkeyed, unkeyedUsageJSON{Address: d.Address, UserAgent: d.UserAgent, Requests: d.Requests, Bytes: d.Bytes})
	}
	out.UnkeyedOthers = unkeyedOthersJSON{Clients: others.Clients, Requests: others.Requests, Bytes: others.Bytes}
	return out, nil
}

// apiKeyLimitsHandler serves POST /api/admin/api-keys/{id}/approve and
// PUT /api/admin/api-keys/{id}.
func (s *Server) apiKeyLimitsHandler(what apiKeyDecision) authedHandler {
	return func(w http.ResponseWriter, r *http.Request, admin *users.User, _ *users.Session) {
		id, ok := apiKeyID(w, r)
		if !ok {
			return
		}
		var req apiKeyLimitsBody
		if !decodeJSON(w, r, &req) {
			return
		}
		l := users.APIKeyLimits{PerDay: req.PerDay, PerMinute: req.PerMinute, Burst: req.Burst, LiveFeed: req.LiveFeed}
		note := unixLines(req.Note)
		var k *users.APIKey
		var err error
		if what == apiKeyApprove {
			k, err = s.auth.st.ApproveAPIKey(id, admin.ID, l, note)
		} else {
			k, err = s.auth.st.SetAPIKeyLimits(id, l, note)
		}
		if err != nil {
			writeAPIKeyError(w, string(what), err)
			return
		}
		detail := apiKeyAuditDetail(id)
		detail["perDay"], detail["perMinute"] = strconv.Itoa(k.PerDay), strconv.Itoa(k.PerMinute)
		detail["burst"], detail["liveFeed"] = strconv.Itoa(k.Burst), strconv.FormatBool(k.LiveFeed)
		s.finishAPIKeyDecision(w, what, k, admin, detail)
	}
}

// apiKeyEndHandler serves POST /api/admin/api-keys/{id}/reject and /revoke.
func (s *Server) apiKeyEndHandler(what apiKeyDecision) authedHandler {
	return func(w http.ResponseWriter, r *http.Request, admin *users.User, _ *users.Session) {
		id, ok := apiKeyID(w, r)
		if !ok {
			return
		}
		var req decideRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		end := s.auth.st.RejectAPIKey
		if what == apiKeyRevoke {
			end = s.auth.st.RevokeAPIKey
		}
		k, err := end(id, admin.ID, unixLines(req.Note))
		if err != nil {
			writeAPIKeyError(w, string(what), err)
			return
		}
		s.finishAPIKeyDecision(w, what, k, admin, apiKeyAuditDetail(id))
	}
}

// finishAPIKeyDecision applies a stored decision to the gate, records and
// mails it, and answers with the key.
func (s *Server) finishAPIKeyDecision(w http.ResponseWriter, what apiKeyDecision, k *users.APIKey, admin *users.User, detail map[string]string) {
	a := s.auth
	a.access.keyChanged(k.ID)
	a.audit(idPtr(admin.ID), "apikey."+string(what), idPtr(k.UserID), detail)
	a.mailAPIKeyDecisionAsync(what, *k)
	rows, err := s.adminAPIKeyRows([]users.APIKey{*k})
	if err != nil {
		writeAPIKeyError(w, "users", err)
		return
	}
	writeJSON(w, rows[0])
}
