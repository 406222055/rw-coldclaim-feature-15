package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const listenAddr = "127.0.0.1:18299"

const (
	RoleSubmitter = "submitter"
	RoleHandler   = "handler"
)

const (
	ErrorCodeRoleRequired      = "ROLE_REQUIRED"
	ErrorCodeInvalidRole       = "INVALID_ROLE"
	ErrorCodePermissionDenied  = "PERMISSION_DENIED"
	ErrorCodeSubmitterRequired = "SUBMITTER_REQUIRED"
)

var (
	validEventTypes = map[string]bool{
		"temperature":    true,
		"delay":          true,
		"package_damage": true,
		"shortage":       true,
	}
	validStatuses = map[string]bool{
		"pending":   true,
		"approved":  true,
		"rejected":  true,
		"more_info": true,
	}
	validRoles = map[string]bool{
		RoleSubmitter: true,
		RoleHandler:   true,
	}
)

type Claim struct {
	ID                 string  `json:"id"`
	ShipmentNo         string  `json:"shipmentNo"`
	StoreName          string  `json:"storeName"`
	ContactName        string  `json:"contactName"`
	EventType          string  `json:"eventType"`
	TemperatureCelsius float64 `json:"temperatureCelsius"`
	RequestedAmount    float64 `json:"requestedAmount"`
	Description        string  `json:"description"`
	Status             string  `json:"status"`
	ApprovedAmount     float64 `json:"approvedAmount"`
	HandlerNote        string  `json:"handlerNote"`
	Submitter          string  `json:"submitter"`
	CreatedAt          string  `json:"createdAt"`
	UpdatedAt          string  `json:"updatedAt"`
}

type AuditEvent struct {
	ID          string `json:"id"`
	Timestamp   string `json:"timestamp"`
	EventType   string `json:"eventType"`
	Role        string `json:"role"`
	Submitter   string `json:"submitter"`
	TargetClaim string `json:"targetClaim,omitempty"`
	Method      string `json:"method"`
	Path        string `json:"path"`
	RemoteAddr  string `json:"remoteAddr"`
	Detail      string `json:"detail"`
	Success     bool   `json:"success"`
	ErrorCode   string `json:"errorCode,omitempty"`
}

type createClaimRequest struct {
	ShipmentNo         string  `json:"shipmentNo"`
	StoreName          string  `json:"storeName"`
	ContactName        string  `json:"contactName"`
	EventType          string  `json:"eventType"`
	TemperatureCelsius float64 `json:"temperatureCelsius"`
	RequestedAmount    float64 `json:"requestedAmount"`
	Description        string  `json:"description"`
}

type resolveClaimRequest struct {
	Status         string  `json:"status"`
	ApprovedAmount float64 `json:"approvedAmount"`
	HandlerNote    string  `json:"handlerNote"`
}

type errorResponse struct {
	Error     string `json:"error"`
	ErrorCode string `json:"errorCode,omitempty"`
}

type claimStore struct {
	mu        sync.RWMutex
	path      string
	claims    []Claim
	auditPath string
	auditMu   sync.RWMutex
	audits    []AuditEvent
}

func main() {
	exePath, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	baseDir := filepath.Dir(exePath)
	store, err := newClaimStore(filepath.Join(baseDir, "data", "claims.json"), filepath.Join(baseDir, "data", "audit.json"))
	if err != nil {
		log.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/claims", store.claimsHandler)
	mux.HandleFunc("/api/claims/", store.claimHandler)
	mux.HandleFunc("/api/role-info", store.roleInfoHandler)
	mux.HandleFunc("/api/stats", store.statsHandler)

	frontendDir := filepath.Clean(filepath.Join(baseDir, "..", "frontend"))
	mux.Handle("/", http.FileServer(http.Dir(frontendDir)))

	log.Printf("coldchain claim service listening on http://%s", listenAddr)
	log.Fatal(http.ListenAndServe(listenAddr, loggingMiddleware(roleContextMiddleware(mux, store))))
}

func newClaimStore(path string, auditPath string) (*claimStore, error) {
	store := &claimStore{path: path, auditPath: auditPath}

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}

	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		store.claims = seedClaims()
		if err := store.saveLocked(); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else if len(strings.TrimSpace(string(content))) == 0 {
		store.claims = seedClaims()
		if err := store.saveLocked(); err != nil {
			return nil, err
		}
	} else {
		var claims []Claim
		if err := json.Unmarshal(content, &claims); err != nil {
			return nil, fmt.Errorf("read claims data: %w", err)
		}
		for i := range claims {
			if claims[i].Submitter == "" {
				claims[i].Submitter = "system_migrated"
			}
		}
		store.claims = claims
		if err := store.saveLocked(); err != nil {
			return nil, err
		}
	}

	auditContent, err := os.ReadFile(auditPath)
	if errors.Is(err, os.ErrNotExist) {
		store.audits = []AuditEvent{}
		if err := store.saveAuditLocked(); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else if len(strings.TrimSpace(string(auditContent))) == 0 {
		store.audits = []AuditEvent{}
		if err := store.saveAuditLocked(); err != nil {
			return nil, err
		}
	} else {
		if err := json.Unmarshal(auditContent, &store.audits); err != nil {
			return nil, fmt.Errorf("read audit data: %w", err)
		}
	}

	return store, nil
}

type contextKey string

const (
	roleKey      contextKey = "role"
	submitterKey contextKey = "submitter"
)

func roleContextMiddleware(next http.Handler, store *claimStore) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			role := strings.TrimSpace(r.Header.Get("X-User-Role"))
			submitter := strings.TrimSpace(r.Header.Get("X-User-Submitter"))
			if submitter != "" {
				if decoded, err := url.QueryUnescape(submitter); err == nil {
					submitter = decoded
				}
			}

			isPublicEndpoint := r.URL.Path == "/api/role-info"

			if !isPublicEndpoint {
				if role == "" {
					store.recordAudit(r, "", submitter, "auth_check", false, ErrorCodeRoleRequired, "角色标识缺失")
					writeErrorWithCode(w, http.StatusUnauthorized, "角色标识缺失，请先选择角色身份", ErrorCodeRoleRequired)
					return
				}
				if !validRoles[role] {
					store.recordAudit(r, role, submitter, "auth_check", false, ErrorCodeInvalidRole, "无效的角色标识")
					writeErrorWithCode(w, http.StatusBadRequest, "无效的角色标识", ErrorCodeInvalidRole)
					return
				}
				if role == RoleSubmitter && submitter == "" {
					store.recordAudit(r, role, submitter, "auth_check", false, ErrorCodeSubmitterRequired, "提交人身份标识缺失")
					writeErrorWithCode(w, http.StatusUnauthorized, "提交人身份标识缺失，请设置提交人名称", ErrorCodeSubmitterRequired)
					return
				}
			}

			ctx := r.Context()
			ctx = context.WithValue(ctx, roleKey, role)
			ctx = context.WithValue(ctx, submitterKey, submitter)
			r = r.WithContext(ctx)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *claimStore) claimsHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.listClaims(w, r)
	case http.MethodPost:
		s.createClaim(w, r)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *claimStore) claimHandler(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/claims/")
	id = strings.TrimSpace(id)
	if id == "" || strings.Contains(id, "/") {
		writeError(w, http.StatusNotFound, "claim not found")
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.getClaim(w, r, id)
	case http.MethodPatch:
		s.resolveClaim(w, r, id)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *claimStore) roleInfoHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"roles":      []string{RoleSubmitter, RoleHandler},
		"roleLabels": map[string]string{RoleSubmitter: "提交人", RoleHandler: "处理人"},
		"validRoles": validRoles,
		"errorCodes": map[string]string{
			ErrorCodeRoleRequired:      "需要提供角色标识",
			ErrorCodeInvalidRole:       "无效的角色",
			ErrorCodePermissionDenied:  "权限不足",
			ErrorCodeSubmitterRequired: "需要提供提交人标识",
		},
	})
}

func (s *claimStore) statsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	role := getRoleFromContext(r)
	submitter := getSubmitterFromContext(r)

	if role == "" {
		writeErrorWithCode(w, http.StatusUnauthorized, "角色标识缺失，请先选择角色身份", ErrorCodeRoleRequired)
		return
	}
	if !validRoles[role] {
		writeErrorWithCode(w, http.StatusBadRequest, "无效的角色标识", ErrorCodeInvalidRole)
		return
	}
	if role == RoleSubmitter && submitter == "" {
		writeErrorWithCode(w, http.StatusUnauthorized, "提交人身份标识缺失，请设置提交人名称", ErrorCodeSubmitterRequired)
		return
	}

	s.mu.RLock()
	var visibleClaims []Claim
	for _, claim := range s.claims {
		if role == RoleSubmitter && claim.Submitter != submitter {
			continue
		}
		visibleClaims = append(visibleClaims, claim)
	}

	totalCount := len(visibleClaims)
	pendingCount := 0
	approvedAmount := 0.0
	requestedAmountTotal := 0.0
	for _, claim := range visibleClaims {
		if claim.Status == "pending" {
			pendingCount++
		}
		approvedAmount += claim.ApprovedAmount
		requestedAmountTotal += claim.RequestedAmount
	}

	response := map[string]interface{}{
		"visible": map[string]interface{}{
			"totalCount":      totalCount,
			"pendingCount":    pendingCount,
			"approvedAmount":  approvedAmount,
			"requestedAmount": requestedAmountTotal,
		},
		"role":      role,
		"submitter": submitter,
	}

	if role == RoleHandler {
		globalTotal := len(s.claims)
		globalPending := 0
		globalApproved := 0.0
		for _, claim := range s.claims {
			if claim.Status == "pending" {
				globalPending++
			}
			globalApproved += claim.ApprovedAmount
		}
		response["global"] = map[string]interface{}{
			"totalCount":     globalTotal,
			"pendingCount":   globalPending,
			"approvedAmount": globalApproved,
		}
	}
	s.mu.RUnlock()

	writeJSON(w, http.StatusOK, response)
}

func getRoleFromContext(r *http.Request) string {
	val := r.Context().Value(roleKey)
	if val == nil {
		return ""
	}
	role, ok := val.(string)
	if !ok {
		return ""
	}
	return role
}

func getSubmitterFromContext(r *http.Request) string {
	val := r.Context().Value(submitterKey)
	if val == nil {
		return ""
	}
	submitter, ok := val.(string)
	if !ok {
		return ""
	}
	return submitter
}

func (s *claimStore) listClaims(w http.ResponseWriter, r *http.Request) {
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	eventType := strings.TrimSpace(r.URL.Query().Get("eventType"))
	role := getRoleFromContext(r)
	submitter := getSubmitterFromContext(r)

	if status != "" && !validStatuses[status] {
		writeError(w, http.StatusBadRequest, "invalid status")
		return
	}
	if eventType != "" && !validEventTypes[eventType] {
		writeError(w, http.StatusBadRequest, "invalid event type")
		return
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var result []Claim
	for _, claim := range s.claims {
		if status != "" && claim.Status != status {
			continue
		}
		if eventType != "" && claim.EventType != eventType {
			continue
		}
		if role == RoleSubmitter && claim.Submitter != submitter {
			continue
		}
		result = append(result, claim)
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].CreatedAt > result[j].CreatedAt
	})

	s.recordAudit(r, role, submitter, "list_claims", true, "", fmt.Sprintf("返回%d条记录", len(result)))

	writeJSON(w, http.StatusOK, result)
}

func (s *claimStore) getClaim(w http.ResponseWriter, r *http.Request, id string) {
	role := getRoleFromContext(r)
	submitter := getSubmitterFromContext(r)

	s.mu.RLock()
	defer s.mu.RUnlock()

	for _, claim := range s.claims {
		if claim.ID == id {
			if role == RoleSubmitter && claim.Submitter != submitter {
				s.recordAudit(r, role, submitter, "get_claim", false, ErrorCodePermissionDenied, fmt.Sprintf("越权查看申请%s", id))
				writeErrorWithCode(w, http.StatusForbidden, "无权查看此申请", ErrorCodePermissionDenied)
				return
			}
			s.recordAudit(r, role, submitter, "get_claim", true, "", fmt.Sprintf("查看申请%s", id))
			writeJSON(w, http.StatusOK, claim)
			return
		}
	}
	writeError(w, http.StatusNotFound, "claim not found")
}

func (s *claimStore) createClaim(w http.ResponseWriter, r *http.Request) {
	role := getRoleFromContext(r)
	submitter := getSubmitterFromContext(r)

	if role == RoleHandler {
		s.recordAudit(r, role, submitter, "create_claim", false, ErrorCodePermissionDenied, "处理人试图创建申请")
		writeErrorWithCode(w, http.StatusForbidden, "处理人无权创建赔付申请，请使用提交人身份", ErrorCodePermissionDenied)
		return
	}

	var req createClaimRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	req.ShipmentNo = strings.TrimSpace(req.ShipmentNo)
	req.StoreName = strings.TrimSpace(req.StoreName)
	req.ContactName = strings.TrimSpace(req.ContactName)
	req.EventType = normalizeKey(req.EventType)
	req.Description = strings.TrimSpace(req.Description)
	if err := validateCreateRequest(req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for _, claim := range s.claims {
		if strings.EqualFold(claim.ShipmentNo, req.ShipmentNo) {
			writeError(w, http.StatusConflict, "shipment claim already exists")
			return
		}
	}
	now := time.Now().Format(time.RFC3339)
	claim := Claim{
		ID:                 nextClaimID(now, len(s.claims)+1),
		ShipmentNo:         req.ShipmentNo,
		StoreName:          req.StoreName,
		ContactName:        req.ContactName,
		EventType:          req.EventType,
		TemperatureCelsius: req.TemperatureCelsius,
		RequestedAmount:    req.RequestedAmount,
		Description:        req.Description,
		Status:             "pending",
		ApprovedAmount:     0,
		HandlerNote:        "",
		Submitter:          submitter,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	s.claims = append(s.claims, claim)
	if err := s.saveLocked(); err != nil {
		writeError(w, http.StatusInternalServerError, "save claim failed")
		return
	}

	s.recordAudit(r, role, submitter, "create_claim", true, "", fmt.Sprintf("创建申请%s, 运单号%s", claim.ID, claim.ShipmentNo))

	writeJSON(w, http.StatusCreated, claim)
}

func (s *claimStore) resolveClaim(w http.ResponseWriter, r *http.Request, id string) {
	role := getRoleFromContext(r)
	submitter := getSubmitterFromContext(r)

	if role != RoleHandler {
		s.recordAudit(r, role, submitter, "resolve_claim", false, ErrorCodePermissionDenied, fmt.Sprintf("非处理人试图处理申请%s", id))
		writeErrorWithCode(w, http.StatusForbidden, "仅处理人可操作申请状态，请使用处理人身份", ErrorCodePermissionDenied)
		return
	}

	var req resolveClaimRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	req.Status = normalizeKey(req.Status)
	req.HandlerNote = strings.TrimSpace(req.HandlerNote)
	if err := validateResolveRequest(req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.claims {
		if s.claims[i].ID != id {
			continue
		}
		oldStatus := s.claims[i].Status
		s.claims[i].Status = req.Status
		s.claims[i].ApprovedAmount = req.ApprovedAmount
		s.claims[i].HandlerNote = req.HandlerNote
		s.claims[i].UpdatedAt = time.Now().Format(time.RFC3339)
		if err := s.saveLocked(); err != nil {
			writeError(w, http.StatusInternalServerError, "save claim failed")
			return
		}
		s.recordAudit(r, role, submitter, "resolve_claim", true, "",
			fmt.Sprintf("处理申请%s: %s -> %s, 赔付金额%.2f", id, oldStatus, req.Status, req.ApprovedAmount))
		writeJSON(w, http.StatusOK, s.claims[i])
		return
	}
	writeError(w, http.StatusNotFound, "claim not found")
}

func (s *claimStore) recordAudit(r *http.Request, role, submitter, eventType string, success bool, errorCode, detail string) {
	now := time.Now()
	event := AuditEvent{
		ID:         fmt.Sprintf("AUD-%s-%06d", now.Format("20060102150405"), len(s.audits)+1),
		Timestamp:  now.Format(time.RFC3339),
		EventType:  eventType,
		Role:       role,
		Submitter:  submitter,
		Method:     r.Method,
		Path:       r.URL.String(),
		RemoteAddr: r.RemoteAddr,
		Detail:     detail,
		Success:    success,
		ErrorCode:  errorCode,
	}

	s.auditMu.Lock()
	defer s.auditMu.Unlock()

	s.audits = append(s.audits, event)
	if len(s.audits) > 10000 {
		s.audits = s.audits[len(s.audits)-10000:]
	}
	_ = s.saveAuditLocked()

	if !success {
		log.Printf("[AUDIT][FAIL] event=%s role=%s submitter=%s code=%s detail=%s",
			eventType, role, submitter, errorCode, detail)
	}
}

func (s *claimStore) saveAuditLocked() error {
	content, err := json.MarshalIndent(s.audits, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.auditPath, content, 0644)
}

func validateCreateRequest(req createClaimRequest) error {
	if len(req.ShipmentNo) < 4 || len(req.ShipmentNo) > 40 {
		return errors.New("shipment number must be 4 to 40 characters")
	}
	if req.StoreName == "" || len(req.StoreName) > 80 {
		return errors.New("store name is required and must be within 80 characters")
	}
	if req.ContactName == "" || len(req.ContactName) > 40 {
		return errors.New("contact name is required and must be within 40 characters")
	}
	if !validEventTypes[req.EventType] {
		return errors.New("invalid event type")
	}
	if req.TemperatureCelsius < -40 || req.TemperatureCelsius > 40 {
		return errors.New("temperature must be between -40 and 40")
	}
	if req.RequestedAmount <= 0 || req.RequestedAmount > 100000 {
		return errors.New("requested amount must be between 0 and 100000")
	}
	if len(req.Description) < 8 || len(req.Description) > 500 {
		return errors.New("description must be 8 to 500 characters")
	}
	return nil
}

func validateResolveRequest(req resolveClaimRequest) error {
	if !validStatuses[req.Status] || req.Status == "pending" {
		return errors.New("status must be approved, rejected, or more_info")
	}
	if req.HandlerNote == "" || len(req.HandlerNote) > 300 {
		return errors.New("handler note is required and must be within 300 characters")
	}
	if req.Status == "approved" {
		if req.ApprovedAmount <= 0 || req.ApprovedAmount > 100000 {
			return errors.New("approved amount must be between 0 and 100000")
		}
		return nil
	}
	if req.ApprovedAmount != 0 {
		return errors.New("approved amount must be 0 unless approved")
	}
	return nil
}

func (s *claimStore) saveLocked() error {
	content, err := json.MarshalIndent(s.claims, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, content, 0644)
}

func seedClaims() []Claim {
	now := time.Now().Add(-2 * time.Hour).Format(time.RFC3339)
	return []Claim{
		{
			ID:                 "CLM-" + time.Now().Format("20060102") + "-0001",
			ShipmentNo:         "SHIP-DEMO-001",
			StoreName:          "Demo Store",
			ContactName:        "Demo Contact",
			EventType:          "temperature",
			TemperatureCelsius: 9.8,
			RequestedAmount:    860,
			Description:        "Frozen goods arrived above agreed temperature for 42 minutes.",
			Status:             "pending",
			ApprovedAmount:     0,
			HandlerNote:        "",
			Submitter:          "demo_submitter",
			CreatedAt:          now,
			UpdatedAt:          now,
		},
	}
}

func nextClaimID(now string, seq int) string {
	parsed, err := time.Parse(time.RFC3339, now)
	if err != nil {
		parsed = time.Now()
	}
	return fmt.Sprintf("CLM-%s-%04d", parsed.Format("20060102"), seq)
}

func normalizeKey(value string) string {
	return strings.TrimSpace(strings.ToLower(value))
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, errorResponse{Error: message})
}

func writeErrorWithCode(w http.ResponseWriter, status int, message string, code string) {
	writeJSON(w, status, errorResponse{Error: message, ErrorCode: code})
}

func loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("%s %s", r.Method, r.URL.String())
		next.ServeHTTP(w, r)
	})
}
