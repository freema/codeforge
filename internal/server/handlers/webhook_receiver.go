package handlers

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/freema/codeforge/internal/config"
	"github.com/freema/codeforge/internal/redisclient"
	"github.com/freema/codeforge/internal/session"
	"github.com/freema/codeforge/internal/settings"
	gitpkg "github.com/freema/codeforge/internal/tool/git"
)

// defaultReviewCLI is the CLI used for webhook-triggered reviews when no
// default is configured.
const defaultReviewCLI = "claude-code"

// WebhookReceiverHandler handles incoming webhooks from GitHub/GitLab.
type WebhookReceiverHandler struct {
	sessionService *session.Service
	redis          *redisclient.Client
	cfg            config.CodeReviewConfig
	settings       *settings.Store    // optional, nil = runtime overrides disabled
	gitlabMembers  GitLabMemberLookup // nil = GitLab note commands are refused
}

// GitLabMemberLookup returns a GitLab user's effective access level on a
// project, or 0 when the user is not a member.
type GitLabMemberLookup func(ctx context.Context, repoURL string, projectID, userID int) (int, error)

// webhookTokenResolver is the part of keys.Resolver the member lookup needs.
type webhookTokenResolver interface {
	ResolveToken(ctx context.Context, repoURL, accessToken, providerKey string) (string, error)
}

// NewGitLabMemberLookup asks the GitLab instance hosting repoURL for the user's
// access level, authenticating with the token resolved for keyName (the key
// webhook-triggered sessions run with).
func NewGitLabMemberLookup(tokens webhookTokenResolver, keyName string) GitLabMemberLookup {
	return func(ctx context.Context, repoURL string, projectID, userID int) (int, error) {
		repo, err := gitpkg.ParseRepoURL(repoURL, nil)
		if err != nil {
			return 0, err
		}
		token, err := tokens.ResolveToken(ctx, repoURL, "", keyName)
		if err != nil {
			return 0, err
		}
		return gitpkg.GitLabAccessLevel(ctx, repo.BaseURL(), token, projectID, userID)
	}
}

// SetGitLabMemberLookup enables GitLab note commands. Without a lookup the
// commenter's access cannot be verified and every command is refused (unless
// code_review.allow_untrusted_authors is set).
func (h *WebhookReceiverHandler) SetGitLabMemberLookup(fn GitLabMemberLookup) {
	h.gitlabMembers = fn
}

// NewWebhookReceiverHandler creates a new webhook receiver handler.
// settingsStore is optional (nil disables runtime review-setting overrides).
func NewWebhookReceiverHandler(sessionService *session.Service, redis *redisclient.Client, cfg config.CodeReviewConfig, settingsStore *settings.Store) *WebhookReceiverHandler {
	return &WebhookReceiverHandler{
		sessionService: sessionService,
		redis:          redis,
		cfg:            cfg,
		settings:       settingsStore,
	}
}

// reviewDefaults resolves the CLI and model for a webhook-triggered review:
// runtime settings (Redis, set via the Settings UI) → code_review.default_cli
// config → built-in default. The model comes from runtime settings only
// (empty = the CLI's own default).
func (h *WebhookReceiverHandler) reviewDefaults(ctx context.Context) (cli, model string) {
	if h.settings != nil {
		rs, err := h.settings.GetReview(ctx)
		if err != nil {
			slog.Warn("review settings lookup failed, falling back to config", "error", err)
		} else {
			cli = rs.DefaultCLI
			model = rs.DefaultModel
		}
	}
	if cli == "" {
		cli = h.cfg.DefaultCLI
	}
	if cli == "" {
		cli = defaultReviewCLI
	}
	return cli, model
}

// --- GitHub webhook types ---

type githubPREvent struct {
	Action      string `json:"action"`
	Number      int    `json:"number"`
	PullRequest struct {
		Number  int    `json:"number"`
		Draft   bool   `json:"draft"`
		HTMLURL string `json:"html_url"`
		// AuthorAssociation is the author's relationship to the repository
		// (OWNER, MEMBER, COLLABORATOR, CONTRIBUTOR, NONE, ...).
		AuthorAssociation string `json:"author_association"`
		Head              struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo *struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	} `json:"pull_request"`
	Repository struct {
		FullName string `json:"full_name"`
		CloneURL string `json:"clone_url"`
		HTMLURL  string `json:"html_url"`
	} `json:"repository"`
}

// isFork reports whether the PR's head branch lives outside the target
// repository, i.e. whether its content could come from someone without push
// access. The head repo's own "fork" flag is deliberately not consulted: it is
// also true for in-repo branches when the target repository is itself a fork
// of something else. What matters is only whether head and base are the same
// project. A deleted or inaccessible head repo (nil) is treated as a fork:
// unknown provenance is never trusted.
func (e *githubPREvent) isFork() bool {
	head := e.PullRequest.Head.Repo
	if head == nil {
		return true
	}
	return !strings.EqualFold(head.FullName, e.Repository.FullName)
}

// isGitLabFork reports whether a merge request's source branch lives in a
// different project than its target, which is GitLab's equivalent of a fork PR.
// Older GitLab versions omit these IDs; a zero value is inconclusive and is
// treated as same-project so that self-hosted instances keep working.
func isGitLabFork(sourceProjectID, targetProjectID int) bool {
	if sourceProjectID == 0 || targetProjectID == 0 {
		return false
	}
	return sourceProjectID != targetProjectID
}

// trustedGitHubAssociation reports whether an author_association value belongs
// to someone with write access to the repository. Everything else — including
// CONTRIBUTOR, which merely means "has had a PR merged before" — is untrusted.
func trustedGitHubAssociation(assoc string) bool {
	switch strings.ToUpper(assoc) {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	default:
		return false
	}
}

// --- GitHub comment types ---

type githubCommentEvent struct {
	Action  string `json:"action"`
	Comment struct {
		Body string `json:"body"`
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		// AuthorAssociation gates command dispatch — /fix passes the comment
		// body straight through as a prompt, so anyone who can comment would
		// otherwise be able to drive a code-writing session.
		AuthorAssociation string `json:"author_association"`
	} `json:"comment"`
	Issue struct {
		Number      int `json:"number"`
		PullRequest *struct {
			URL string `json:"url"`
		} `json:"pull_request"`
	} `json:"issue"`
	Repository struct {
		FullName string `json:"full_name"`
		CloneURL string `json:"clone_url"`
		HTMLURL  string `json:"html_url"`
	} `json:"repository"`
}

// --- GitLab note types ---

type gitlabNoteEvent struct {
	ObjectKind       string `json:"object_kind"`
	ObjectAttributes struct {
		Note         string `json:"note"`
		NoteableType string `json:"noteable_type"` //nolint:misspell // GitLab API uses "noteable_type"
		System       bool   `json:"system"`
		ProjectID    int    `json:"project_id"`
	} `json:"object_attributes"`
	MergeRequest *struct {
		IID             int    `json:"iid"`
		SourceBranch    string `json:"source_branch"`
		TargetBranch    string `json:"target_branch"`
		SourceProjectID int    `json:"source_project_id"`
		TargetProjectID int    `json:"target_project_id"`
	} `json:"merge_request"`
	User struct {
		ID       int    `json:"id"`
		Username string `json:"username"`
	} `json:"user"`
	Project struct {
		ID                int    `json:"id"`
		PathWithNamespace string `json:"path_with_namespace"`
		HTTPURLToRepo     string `json:"http_url_to_repo"`
	} `json:"project"`
}

// gitlabNoteAuthorAccess looks up the note author's access level on the project the
// note was posted in.
func (h *WebhookReceiverHandler) gitlabNoteAuthorAccess(ctx context.Context, e *gitlabNoteEvent) (int, error) {
	if h.gitlabMembers == nil {
		return 0, errors.New("member lookup not configured")
	}
	projectID := e.Project.ID
	if projectID == 0 {
		projectID = e.ObjectAttributes.ProjectID
	}
	if projectID == 0 || e.User.ID == 0 {
		return 0, errors.New("note event carries no project or user id")
	}
	return h.gitlabMembers(ctx, e.Project.HTTPURLToRepo, projectID, e.User.ID)
}

// --- GitLab webhook types ---

type gitlabMREvent struct {
	ObjectKind       string `json:"object_kind"`
	ObjectAttributes struct {
		IID             int    `json:"iid"`
		Action          string `json:"action"`
		SourceBranch    string `json:"source_branch"`
		TargetBranch    string `json:"target_branch"`
		SourceProjectID int    `json:"source_project_id"`
		TargetProjectID int    `json:"target_project_id"`
		WorkInProgress  bool   `json:"work_in_progress"`
		Draft           bool   `json:"draft"`
		URL             string `json:"url"`
		Title           string `json:"title"`
		LastCommit      struct {
			ID string `json:"id"`
		} `json:"last_commit"`
	} `json:"object_attributes"`
	Project struct {
		PathWithNamespace string `json:"path_with_namespace"`
		HTTPURLToRepo     string `json:"http_url_to_repo"`
	} `json:"project"`
}

// GitHubWebhook handles POST /api/v1/webhooks/github.
func (h *WebhookReceiverHandler) GitHubWebhook(w http.ResponseWriter, r *http.Request) {
	log := slog.With("handler", "github_webhook")

	if h.cfg.WebhookSecrets.GitHub == "" {
		writeError(w, http.StatusServiceUnavailable, "GitHub webhook secret not configured")
		return
	}

	// Read body for signature verification
	body, err := io.ReadAll(io.LimitReader(r.Body, 5<<20)) // 5MB limit
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to read request body")
		return
	}

	// Verify HMAC-SHA256 signature
	sig := r.Header.Get("X-Hub-Signature-256")
	if !verifyGitHubSignature(body, sig, h.cfg.WebhookSecrets.GitHub) {
		log.Warn("github webhook: invalid signature")
		writeError(w, http.StatusUnauthorized, "invalid signature")
		return
	}

	// Route by event type
	eventType := r.Header.Get("X-GitHub-Event")
	switch eventType {
	case "pull_request":
		h.handleGitHubPR(w, r, body, log)
	case "issue_comment":
		h.handleGitHubComment(w, r, body, log)
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": fmt.Sprintf("event %s not handled", eventType)})
	}
}

// handleGitHubPR handles pull_request events (opened, synchronize, reopened).
func (h *WebhookReceiverHandler) handleGitHubPR(w http.ResponseWriter, r *http.Request, body []byte, log *slog.Logger) {
	var event githubPREvent
	if err := json.Unmarshal(body, &event); err != nil {
		writeError(w, http.StatusBadRequest, "failed to parse webhook payload")
		return
	}

	switch event.Action {
	case "opened", "synchronize", "reopened":
		// proceed
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": fmt.Sprintf("action %s not handled", event.Action)})
		return
	}

	if event.PullRequest.Draft && !h.cfg.ReviewDrafts {
		writeJSON(w, http.StatusOK, map[string]string{"status": "skipped", "reason": "draft PR"})
		return
	}

	// A valid HMAC signature proves GitHub sent this event. It says nothing
	// about who opened the pull request.
	//
	// Reviewing a fork PR means fetching pull/{n}/head — code chosen by the
	// author — into a workspace and running the AI CLI over it with approvals
	// disabled. Anyone able to open a PR would otherwise be able to execute
	// code here. Fork PRs are therefore reviewed only for authors with write
	// access, unless the operator has explicitly accepted that risk.
	if event.isFork() && !trustedGitHubAssociation(event.PullRequest.AuthorAssociation) && !h.cfg.AllowUntrustedAuthors {
		log.Warn("github webhook: skipping fork PR from untrusted author",
			"pr", event.PullRequest.Number,
			"repo", event.Repository.FullName,
			"author_association", event.PullRequest.AuthorAssociation,
		)
		writeJSON(w, http.StatusOK, map[string]string{
			"status": "skipped",
			"reason": "fork PR from an author without write access (set code_review.allow_untrusted_authors to override)",
		})
		return
	}

	repoURL := event.Repository.CloneURL
	if repoURL == "" {
		repoURL = event.Repository.HTMLURL
	}

	keyName := h.cfg.DefaultKeyName
	if keyName == "" {
		writeError(w, http.StatusBadRequest, "code_review.default_key_name not configured")
		return
	}

	cli, model := h.reviewDefaults(r.Context())

	prNumber := event.PullRequest.Number
	if prNumber == 0 {
		prNumber = event.Number
	}

	headSHA := event.PullRequest.Head.SHA
	if headSHA != "" && h.redis != nil {
		dedupKey := h.redis.Key("webhook:dedup", repoURL, fmt.Sprintf("%d", prNumber), headSHA)
		ttl := time.Duration(h.cfg.WebhookDedupTTL) * time.Second
		if ttl <= 0 {
			ttl = time.Hour
		}
		set, err := h.redis.Unwrap().SetNX(r.Context(), dedupKey, "1", ttl).Result()
		if err != nil {
			log.Warn("github webhook: dedup check failed, proceeding", "error", err)
		} else if !set {
			log.Info("github webhook: duplicate webhook, skipping", "pr", prNumber, "sha", headSHA)
			writeJSON(w, http.StatusOK, map[string]string{"status": "deduplicated"})
			return
		}
	}

	req := session.CreateSessionRequest{
		Priority:    session.PriorityBackground,
		RepoURL:     repoURL,
		ProviderKey: keyName,
		Prompt:      fmt.Sprintf("Review pull request #%d", prNumber),
		SessionType: "pr_review",
		Config: &session.Config{
			CLI:          cli,
			AIModel:      model,
			SourceBranch: event.PullRequest.Head.Ref,
			TargetBranch: event.PullRequest.Base.Ref,
			PRNumber:     prNumber,
			OutputMode:   "post_comments",
		},
	}

	t, err := h.sessionService.Create(r.Context(), req)
	if err != nil {
		log.Error("github webhook: failed to create session", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create review session")
		return
	}

	log.Info("github webhook: review session created",
		"task_id", t.ID,
		"pr_number", prNumber,
		"repo", event.Repository.FullName,
	)

	writeJSON(w, http.StatusCreated, map[string]interface{}{
		"status":  "created",
		"task_id": t.ID,
	})
}

// handleGitHubComment handles issue_comment events for PR command dispatch.
// Supported commands: /review, /fix-cr, /fix <instruction>
func (h *WebhookReceiverHandler) handleGitHubComment(w http.ResponseWriter, r *http.Request, body []byte, log *slog.Logger) {
	var event githubCommentEvent
	if err := json.Unmarshal(body, &event); err != nil {
		writeError(w, http.StatusBadRequest, "failed to parse comment webhook")
		return
	}

	// Only handle new comments
	if event.Action != "created" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "not a created comment"})
		return
	}

	// Only handle comments on PRs
	if event.Issue.PullRequest == nil {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "not a PR comment"})
		return
	}

	cmd, arg := parseForgeCommand(event.Comment.Body)
	if cmd == "" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "no forge command found"})
		return
	}

	// Comment commands are the most powerful entry point in the system: /fix
	// forwards the rest of the comment verbatim as the prompt for a session
	// that writes code and pushes it. On a public repository, comments are
	// open to everyone, so the author's write access — not the fact that the
	// event is authentically from GitHub — is what makes dispatch safe.
	if !trustedGitHubAssociation(event.Comment.AuthorAssociation) && !h.cfg.AllowUntrustedAuthors {
		log.Warn("github webhook: ignoring forge command from untrusted author",
			"command", cmd,
			"pr", event.Issue.Number,
			"repo", event.Repository.FullName,
			"user", event.Comment.User.Login,
			"author_association", event.Comment.AuthorAssociation,
		)
		writeJSON(w, http.StatusOK, map[string]string{
			"status": "ignored",
			"reason": "commenter has no write access (set code_review.allow_untrusted_authors to override)",
		})
		return
	}

	repoURL := event.Repository.CloneURL
	if repoURL == "" {
		repoURL = event.Repository.HTMLURL
	}
	prNumber := event.Issue.Number

	log.Info("github webhook: forge command received",
		"command", cmd,
		"arg", arg,
		"pr", prNumber,
		"repo", event.Repository.FullName,
		"user", event.Comment.User.Login,
		"author_association", event.Comment.AuthorAssociation,
	)

	keyName := h.cfg.DefaultKeyName
	if keyName == "" {
		writeError(w, http.StatusBadRequest, "code_review.default_key_name not configured")
		return
	}

	cli, model := h.reviewDefaults(r.Context())

	switch cmd {
	case "review":
		// Find existing session or create new pr_review session
		existing, _ := h.sessionService.FindByPR(r.Context(), repoURL, prNumber)
		if existing != nil {
			// Start review on existing session
			t, err := h.sessionService.StartReviewAsyncAs(r.Context(), existing.ID, cli, model, session.PriorityBackground)
			if err != nil {
				log.Error("github webhook: failed to start review", "task_id", existing.ID, "error", err)
				writeError(w, http.StatusInternalServerError, "failed to start review")
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]interface{}{
				"status":  "review_started",
				"task_id": t.ID,
			})
			return
		}
		// No existing session — create fresh pr_review
		req := session.CreateSessionRequest{
			Priority:    session.PriorityBackground,
			RepoURL:     repoURL,
			ProviderKey: keyName,
			Prompt:      fmt.Sprintf("Review pull request #%d", prNumber),
			SessionType: "pr_review",
			Config: &session.Config{
				CLI:            cli,
				AIModel:        model,
				PRNumber:       prNumber,
				OutputMode:     "post_comments",
				AutoPostReview: true,
			},
		}
		t, err := h.sessionService.Create(r.Context(), req)
		if err != nil {
			log.Error("github webhook: failed to create review session", "error", err)
			writeError(w, http.StatusInternalServerError, "failed to create review session")
			return
		}
		writeJSON(w, http.StatusCreated, map[string]interface{}{
			"status":  "review_created",
			"task_id": t.ID,
		})

	case "fix-cr", "fix":
		existing, _ := h.sessionService.FindByPR(r.Context(), repoURL, prNumber)
		if existing == nil {
			writeError(w, http.StatusNotFound, fmt.Sprintf("no session found for PR #%d — run /review first", prNumber))
			return
		}

		prompt := "Fix all issues from the code review comments on this PR."
		if arg != "" {
			prompt = arg
		}

		// Enable auto-review after fix so results get posted back
		if existing.Config == nil {
			existing.Config = &session.Config{}
		}
		existing.Config.AutoReviewAfterFix = true
		existing.Config.AutoPostReview = true
		if err := h.sessionService.UpdateConfig(r.Context(), existing.ID, existing.Config); err != nil {
			log.Warn("github webhook: failed to persist config update", "error", err)
		}

		t, err := h.sessionService.InstructAs(r.Context(), existing.ID, prompt, session.PriorityBackground)
		if err != nil {
			log.Error("github webhook: failed to instruct fix", "task_id", existing.ID, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to start fix")
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]interface{}{
			"status":  "fix_started",
			"task_id": t.ID,
		})

	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": fmt.Sprintf("unknown command: %s", cmd)})
	}
}

// GitLabWebhook handles POST /api/v1/webhooks/gitlab.
func (h *WebhookReceiverHandler) GitLabWebhook(w http.ResponseWriter, r *http.Request) {
	log := slog.With("handler", "gitlab_webhook")

	if h.cfg.WebhookSecrets.GitLab == "" {
		writeError(w, http.StatusServiceUnavailable, "GitLab webhook secret not configured")
		return
	}

	// Verify secret token
	token := r.Header.Get("X-Gitlab-Token")
	if subtle.ConstantTimeCompare([]byte(token), []byte(h.cfg.WebhookSecrets.GitLab)) != 1 {
		log.Warn("gitlab webhook: invalid token")
		writeError(w, http.StatusUnauthorized, "invalid token")
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 5<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to read request body")
		return
	}

	// Route by event type
	eventType := r.Header.Get("X-Gitlab-Event")
	switch eventType {
	case "Merge Request Hook":
		h.handleGitLabMR(w, r, body, log)
	case "Note Hook":
		h.handleGitLabNote(w, r, body, log)
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": fmt.Sprintf("event %s not handled", eventType)})
	}
}

// handleGitLabMR handles Merge Request Hook events.
func (h *WebhookReceiverHandler) handleGitLabMR(w http.ResponseWriter, r *http.Request, body []byte, log *slog.Logger) {
	var event gitlabMREvent
	if err := json.Unmarshal(body, &event); err != nil {
		writeError(w, http.StatusBadRequest, "failed to parse webhook payload")
		return
	}

	switch event.ObjectAttributes.Action {
	case "open", "update", "reopen":
		// proceed
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": fmt.Sprintf("action %s not handled", event.ObjectAttributes.Action)})
		return
	}

	if (event.ObjectAttributes.Draft || event.ObjectAttributes.WorkInProgress) && !h.cfg.ReviewDrafts {
		writeJSON(w, http.StatusOK, map[string]string{"status": "skipped", "reason": "draft/WIP MR"})
		return
	}

	// A merge request whose source branch lives in a different project is a
	// fork MR: its diff is authored by someone outside the target project, and
	// reviewing it executes their code on this server.
	//
	// GitLab webhook payloads carry no equivalent of GitHub's
	// author_association, so membership cannot be checked without an extra API
	// call. Fork MRs are therefore skipped outright unless the operator opts in.
	if isGitLabFork(event.ObjectAttributes.SourceProjectID, event.ObjectAttributes.TargetProjectID) && !h.cfg.AllowUntrustedAuthors {
		log.Warn("gitlab webhook: skipping fork MR",
			"mr", event.ObjectAttributes.IID,
			"repo", event.Project.PathWithNamespace,
			"source_project_id", event.ObjectAttributes.SourceProjectID,
			"target_project_id", event.ObjectAttributes.TargetProjectID,
		)
		writeJSON(w, http.StatusOK, map[string]string{
			"status": "skipped",
			"reason": "fork MR (set code_review.allow_untrusted_authors to override)",
		})
		return
	}

	keyName := h.cfg.DefaultKeyName
	if keyName == "" {
		writeError(w, http.StatusBadRequest, "code_review.default_key_name not configured")
		return
	}

	cli, model := h.reviewDefaults(r.Context())

	repoURL := event.Project.HTTPURLToRepo
	mrIID := event.ObjectAttributes.IID

	lastCommitID := event.ObjectAttributes.LastCommit.ID
	if lastCommitID != "" && h.redis != nil {
		dedupKey := h.redis.Key("webhook:dedup", repoURL, fmt.Sprintf("%d", mrIID), lastCommitID)
		ttl := time.Duration(h.cfg.WebhookDedupTTL) * time.Second
		if ttl <= 0 {
			ttl = time.Hour
		}
		set, err := h.redis.Unwrap().SetNX(r.Context(), dedupKey, "1", ttl).Result()
		if err != nil {
			log.Warn("gitlab webhook: dedup check failed, proceeding", "error", err)
		} else if !set {
			log.Info("gitlab webhook: duplicate webhook, skipping", "mr", mrIID, "sha", lastCommitID)
			writeJSON(w, http.StatusOK, map[string]string{"status": "deduplicated"})
			return
		}
	}

	req := session.CreateSessionRequest{
		Priority:    session.PriorityBackground,
		RepoURL:     repoURL,
		ProviderKey: keyName,
		Prompt:      fmt.Sprintf("Review merge request !%d: %s", mrIID, event.ObjectAttributes.Title),
		SessionType: "pr_review",
		Config: &session.Config{
			CLI:          cli,
			AIModel:      model,
			SourceBranch: event.ObjectAttributes.SourceBranch,
			TargetBranch: event.ObjectAttributes.TargetBranch,
			PRNumber:     mrIID,
			OutputMode:   "post_comments",
		},
	}

	t, err := h.sessionService.Create(r.Context(), req)
	if err != nil {
		log.Error("gitlab webhook: failed to create session", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create review session")
		return
	}

	log.Info("gitlab webhook: review session created",
		"task_id", t.ID,
		"mr_iid", mrIID,
		"repo", event.Project.PathWithNamespace,
	)

	writeJSON(w, http.StatusCreated, map[string]interface{}{
		"status":  "created",
		"task_id": t.ID,
	})
}

// handleGitLabNote handles Note Hook events for MR command dispatch.
func (h *WebhookReceiverHandler) handleGitLabNote(w http.ResponseWriter, r *http.Request, body []byte, log *slog.Logger) {
	var event gitlabNoteEvent
	if err := json.Unmarshal(body, &event); err != nil {
		writeError(w, http.StatusBadRequest, "failed to parse note webhook")
		return
	}

	// GitLab emits system notes (pushes, assignments, status changes) with
	// system: true — these are never user commands, so never dispatch on them.
	if event.ObjectAttributes.System {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "system note"})
		return
	}

	// Only handle MR notes
	if event.ObjectAttributes.NoteableType != "MergeRequest" || event.MergeRequest == nil {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "not a MR note"})
		return
	}

	cmd, arg := parseForgeCommand(event.ObjectAttributes.Note)
	if cmd == "" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "no forge command found"})
		return
	}

	// Same reasoning as the GitHub comment path: /fix turns the note body into
	// the prompt of a code-writing session. Commands on fork MRs are refused
	// outright, and on any MR the author must be able to push to the project.
	if isGitLabFork(event.MergeRequest.SourceProjectID, event.MergeRequest.TargetProjectID) && !h.cfg.AllowUntrustedAuthors {
		log.Warn("gitlab webhook: ignoring forge command on fork MR",
			"command", cmd,
			"mr", event.MergeRequest.IID,
			"repo", event.Project.PathWithNamespace,
			"user", event.User.Username,
		)
		writeJSON(w, http.StatusOK, map[string]string{
			"status": "ignored",
			"reason": "forge commands are disabled on fork MRs (set code_review.allow_untrusted_authors to override)",
		})
		return
	}

	// Note hooks do not carry the author's role, so it is looked up through the
	// API: Developer (30) or above, the GitLab counterpart of GitHub's
	// OWNER/MEMBER/COLLABORATOR. Anything that prevents confirming it — no
	// lookup, missing IDs, an API error — drops the command.
	if !h.cfg.AllowUntrustedAuthors {
		level, err := h.gitlabNoteAuthorAccess(r.Context(), &event)
		if err != nil || level < gitpkg.GitLabDeveloperAccess {
			log.Warn("gitlab webhook: ignoring forge command from author without push access",
				"command", cmd,
				"mr", event.MergeRequest.IID,
				"repo", event.Project.PathWithNamespace,
				"user", event.User.Username,
				"access_level", level,
				"error", err,
			)
			writeJSON(w, http.StatusOK, map[string]string{
				"status": "ignored",
				"reason": "commenter has no developer access (set code_review.allow_untrusted_authors to override)",
			})
			return
		}
	}

	repoURL := event.Project.HTTPURLToRepo
	mrIID := event.MergeRequest.IID

	log.Info("gitlab webhook: forge command received",
		"command", cmd,
		"arg", arg,
		"mr", mrIID,
		"repo", event.Project.PathWithNamespace,
	)

	keyName := h.cfg.DefaultKeyName
	if keyName == "" {
		writeError(w, http.StatusBadRequest, "code_review.default_key_name not configured")
		return
	}

	cli, model := h.reviewDefaults(r.Context())

	switch cmd {
	case "review":
		existing, _ := h.sessionService.FindByPR(r.Context(), repoURL, mrIID)
		if existing != nil {
			t, err := h.sessionService.StartReviewAsyncAs(r.Context(), existing.ID, cli, model, session.PriorityBackground)
			if err != nil {
				log.Error("gitlab webhook: failed to start review", "task_id", existing.ID, "error", err)
				writeError(w, http.StatusInternalServerError, "failed to start review")
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]interface{}{
				"status":  "review_started",
				"task_id": t.ID,
			})
			return
		}
		req := session.CreateSessionRequest{
			Priority:    session.PriorityBackground,
			RepoURL:     repoURL,
			ProviderKey: keyName,
			Prompt:      fmt.Sprintf("Review merge request !%d", mrIID),
			SessionType: "pr_review",
			Config: &session.Config{
				CLI:            cli,
				AIModel:        model,
				SourceBranch:   event.MergeRequest.SourceBranch,
				TargetBranch:   event.MergeRequest.TargetBranch,
				PRNumber:       mrIID,
				OutputMode:     "post_comments",
				AutoPostReview: true,
			},
		}
		t, err := h.sessionService.Create(r.Context(), req)
		if err != nil {
			log.Error("gitlab webhook: failed to create review session", "error", err)
			writeError(w, http.StatusInternalServerError, "failed to create review session")
			return
		}
		writeJSON(w, http.StatusCreated, map[string]interface{}{
			"status":  "review_created",
			"task_id": t.ID,
		})

	case "fix-cr", "fix":
		existing, _ := h.sessionService.FindByPR(r.Context(), repoURL, mrIID)
		if existing == nil {
			writeError(w, http.StatusNotFound, fmt.Sprintf("no session found for MR !%d — run /review first", mrIID))
			return
		}

		prompt := "Fix all issues from the code review comments on this MR."
		if arg != "" {
			prompt = arg
		}

		if existing.Config == nil {
			existing.Config = &session.Config{}
		}
		existing.Config.AutoReviewAfterFix = true
		existing.Config.AutoPostReview = true
		if err := h.sessionService.UpdateConfig(r.Context(), existing.ID, existing.Config); err != nil {
			log.Warn("gitlab webhook: failed to persist config update", "error", err)
		}

		t, err := h.sessionService.InstructAs(r.Context(), existing.ID, prompt, session.PriorityBackground)
		if err != nil {
			log.Error("gitlab webhook: failed to instruct fix", "task_id", existing.ID, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to start fix")
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]interface{}{
			"status":  "fix_started",
			"task_id": t.ID,
		})

	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": fmt.Sprintf("unknown command: %s", cmd)})
	}
}

// parseForgeCommand extracts a forge command from a comment body.
// Supported: /review, /fix-cr, /fix <instruction>, /codeforge <command>
func parseForgeCommand(body string) (cmd string, arg string) {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)

		// Strip /codeforge prefix
		if strings.HasPrefix(line, "/codeforge ") {
			line = "/" + strings.TrimSpace(strings.TrimPrefix(line, "/codeforge "))
		}

		if !strings.HasPrefix(line, "/") {
			continue
		}

		// Remove the leading /
		line = line[1:]

		// Split into command and argument
		parts := strings.SplitN(line, " ", 2)
		command := strings.ToLower(parts[0])

		switch command {
		case "review", "fix-cr", "fix":
			argument := ""
			if len(parts) > 1 {
				argument = strings.TrimSpace(parts[1])
			}
			return command, argument
		}
	}
	return "", ""
}

// verifyGitHubSignature verifies the HMAC-SHA256 signature from GitHub.
func verifyGitHubSignature(payload []byte, signature, secret string) bool {
	if !strings.HasPrefix(signature, "sha256=") {
		return false
	}
	sig, err := hex.DecodeString(strings.TrimPrefix(signature, "sha256="))
	if err != nil {
		return false
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	expected := mac.Sum(nil)

	return hmac.Equal(sig, expected)
}
