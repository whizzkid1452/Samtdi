package collaboration

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type invitationMailTransport func(*http.Request) (*http.Response, error)

func (send invitationMailTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return send(request)
}

func TestProjectInvitationEmailDelivery(t *testing.T) {
	team := newWebTeam(t)
	type deliveryRequest struct {
		From string   `json:"from"`
		To   []string `json:"to"`
		Text string   `json:"text"`
		key  string
	}
	requests := make(chan deliveryRequest, 3)
	client := &http.Client{Transport: invitationMailTransport(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodPost || request.URL.String() != "https://api.resend.com/emails" ||
			request.Header.Get("Authorization") != "Bearer test-sending-key" || request.Header.Get("Content-Type") != "application/json" {
			t.Error("unexpected request to email provider")
		}
		defer request.Body.Close()
		mail := deliveryRequest{key: request.Header.Get("Idempotency-Key")}
		if err := json.NewDecoder(request.Body).Decode(&mail); err != nil {
			return nil, err
		}

		var committedRecipient string
		id := strings.TrimPrefix(mail.key, "project-invitation/")
		err := team.server.pool.QueryRow(request.Context(), "SELECT email FROM invitations WHERE id=$1", id).Scan(&committedRecipient)
		if err != nil || len(mail.To) != 1 || mail.To[0] != committedRecipient {
			t.Error("the email must go to the recipient of a committed invitation")
		}
		requests <- mail

		if committedRecipient == "unconfirmed@example.test" {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"id":"message-id"}`))}, nil
	})}
	mailer, err := newProjectInvitationMailer(ProjectInvitationEmailConfig{
		ResendAPIKey: "test-sending-key", From: "no-reply@example.test",
	}, client)
	if err != nil {
		t.Fatal(err)
	}
	team.server.inviteMailer = mailer

	team.call("editor", "POST", "./invitations", map[string]string{"email": "denied@example.test", "role": "reviewer"}, 403, nil)
	if len(requests) != 0 {
		t.Fatal("a forbidden invitation triggered email delivery")
	}

	for _, testCase := range []struct{ email, expectedDelivery string }{
		{"accepted@example.test", "accepted"},
		{"unconfirmed@example.test", "unconfirmed"},
	} {
		t.Run(testCase.expectedDelivery, func(t *testing.T) {
			var invitation struct {
				ID            string `json:"id"`
				PreviewURL    string `json:"preview_url"`
				EmailDelivery string `json:"email_delivery"`
			}
			team.call("owner", "POST", "./invitations", map[string]string{"email": testCase.email, "role": "reviewer"}, 201, &invitation)
			if invitation.EmailDelivery != testCase.expectedDelivery {
				t.Fatalf("email delivery = %q, want %q", invitation.EmailDelivery, testCase.expectedDelivery)
			}
			select {
			case mail := <-requests:
				if mail.From != "사맛디 <no-reply@example.test>" || mail.key != "project-invitation/"+invitation.ID ||
					!strings.Contains(mail.Text, "Git Test") || !strings.Contains(mail.Text, invitation.PreviewURL) {
					t.Fatal("email is missing the expected sender, invitation link, project title, or idempotency key")
				}
			default:
				t.Fatal("expected the invitation email to be requested")
			}
			token := strings.TrimPrefix(invitation.PreviewURL, team.url+"/invite/")
			var preview webInvitationPreview
			team.call("", "GET", "/v1/auth/invitations/"+token, nil, 200, &preview)
			if preview.Kind != "project" || preview.Role != "reviewer" {
				t.Fatal("the email and copyable link must open the project invitation preview")
			}
		})
	}
}
