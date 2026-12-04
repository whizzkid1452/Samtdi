package collaboration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const projectInvitationEmailTimeout = 5 * time.Second

type ProjectInvitationEmailConfig struct {
	ResendAPIKey string
	From         string
}

type projectInvitationMailer struct {
	client *http.Client
	apiKey string
	from   string
}

type projectInvitationEmail struct {
	id           string
	recipient    string
	projectTitle string
	previewURL   string
}

func newProjectInvitationMailer(config ProjectInvitationEmailConfig, client *http.Client) (*projectInvitationMailer, error) {
	apiKey := strings.TrimSpace(config.ResendAPIKey)
	from := strings.TrimSpace(config.From)
	if apiKey == "" && from == "" {
		return nil, nil
	}
	if apiKey == "" || from == "" {
		return nil, errors.New("RESEND_API_KEY and SAMTDI_INVITE_EMAIL_FROM must be set together")
	}
	address, err := verifiedEmail(from)
	if err != nil {
		return nil, errors.New("SAMTDI_INVITE_EMAIL_FROM must be a sender email address")
	}
	return &projectInvitationMailer{client: client, apiKey: apiKey, from: "사맛디 <" + address + ">"}, nil
}

func (m *projectInvitationMailer) deliver(ctx context.Context, invitation projectInvitationEmail) string {
	if m == nil {
		return "not_configured"
	}

	// The invitation is already committed, so a browser disconnect should not cancel delivery.
	delivery, cancel := context.WithTimeout(context.WithoutCancel(ctx), projectInvitationEmailTimeout)
	defer cancel()
	if err := m.send(delivery, invitation); err != nil {
		slog.Warn("project invitation email delivery not confirmed", "invitation_id", invitation.id, "reason", err)
		return "unconfirmed"
	}
	return "accepted"
}

func (m *projectInvitationMailer) send(ctx context.Context, invitation projectInvitationEmail) error {
	payload, err := json.Marshal(struct {
		From    string   `json:"from"`
		To      []string `json:"to"`
		Subject string   `json:"subject"`
		Text    string   `json:"text"`
	}{
		From:    m.from,
		To:      []string{invitation.recipient},
		Subject: "사맛디 프로젝트에 초대받았어요",
		Text: fmt.Sprintf("사맛디의 ‘%s’ 프로젝트에 초대받았어요.\n\n아래 링크를 열고 이 메일을 받은 주소로 로그인한 뒤 초대를 수락해 주세요.\n\n%s\n",
			invitation.projectTitle, invitation.previewURL),
	})
	if err != nil {
		return errors.New("could not encode email request")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.resend.com/emails", bytes.NewReader(payload))
	if err != nil {
		return errors.New("could not create email request")
	}
	request.Header.Set("Authorization", "Bearer "+m.apiKey)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", "project-invitation/"+invitation.id)

	response, err := m.client.Do(request)
	if err != nil {
		return errors.New("email provider request failed")
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("email provider returned HTTP %d", response.StatusCode)
	}

	var receipt struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&receipt); err != nil || receipt.ID == "" {
		return errors.New("email provider did not return a receipt")
	}
	return nil
}
