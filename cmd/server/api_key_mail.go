package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/meshcore-analyzer/mailer"
	"github.com/meshcore-analyzer/users"
)

// The mail_log purposes and mail tags of the API key mails.
const (
	apiKeyRequestPurpose  = "api-key-request"
	apiKeyDecisionPurpose = "api-key-decision"
)

// mailAPIKeyRequestAsync tells every active admin about the new request k of
// requester in the background; waitAudits waits for it too.
func (a *authService) mailAPIKeyRequestAsync(k users.APIKey, requester users.User) {
	a.auditWG.Add(1)
	go func() {
		defer a.auditWG.Done()
		admins, err := a.st.List(users.ListFilter{Status: users.StatusActive, Role: users.RoleAdmin})
		if err != nil {
			log.Printf("[api-access] request for key #%d: list admins, nothing mailed: %v", k.ID, err)
			return
		}
		a.sendAPIKeyMails(admins, apiKeyRequestPurpose, func(u *users.User) mailer.Message {
			return a.apiKeyRequestMail(u, &k, requester.DisplayName)
		})
	}()
}

// mailAPIKeyDecisionAsync tells the owner of k what an admin decided, in the
// background.
func (a *authService) mailAPIKeyDecisionAsync(what apiKeyDecision, k users.APIKey) {
	a.auditWG.Add(1)
	go func() {
		defer a.auditWG.Done()
		u, err := a.st.GetByID(k.UserID)
		if err != nil {
			log.Printf("[api-access] %s of key #%d: owner not mailed: %v", what, k.ID, err)
			return
		}
		if u.Status == users.StatusActive {
			a.sendAPIKeyMails([]users.User{*u}, apiKeyDecisionPurpose, func(u *users.User) mailer.Message {
				return a.apiKeyDecisionMail(u, what, &k)
			})
		}
	}()
}

// sendAPIKeyMails skips addresses that bounce. Each send has its own timeout,
// so a slow one does not cost the next. sendMail logs a failure.
func (a *authService) sendAPIKeyMails(to []users.User, purpose string, build func(*users.User) mailer.Message) {
	for i := range to {
		if to[i].EmailBouncing {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), notifySendTimeout)
		_ = a.sendMail(ctx, &to[i], purpose, build(&to[i]))
		cancel()
	}
}

// filledLines returns the lines of text that are not blank.
func filledLines(text string) []string {
	return slices.DeleteFunc(strings.Split(text, "\n"), func(l string) bool { return strings.TrimSpace(l) == "" })
}

func (a *authService) apiKeyRequestMail(u *users.User, k *users.APIKey, requesterName string) mailer.Message {
	who := mailSafeText(requesterName)
	name := mailSafeText(k.Name)
	lines := []string{"Name: " + k.Name}
	if k.URL != "" {
		lines = append(lines, "Site or app: "+k.URL)
	}
	return a.render(u.Email, u.DisplayName, apiKeyRequestPurpose, mailContent{
		subject:  who + " asked for an API key: " + name,
		greeting: "Hello " + u.DisplayName + ",",
		paragraphs: []string{
			fmt.Sprintf("%s (user #%d) asked for an API key on %s.", who, k.UserID, a.set.baseURL.Host),
			fmt.Sprintf("Expected requests per day: %d", k.ExpectedPerDay),
		},
		quote:       mailQuote{title: "Written by the requester", lines: append(lines, filledLines(k.Purpose)...)},
		actionLabel: "Review the request", actionURL: a.set.baseURL.String() + "/#/admin?tab=api",
	})
}

func (a *authService) apiKeyDecisionMail(u *users.User, what apiKeyDecision, k *users.APIKey) mailer.Message {
	name := mailSafeText(k.Name)
	feed := "without the live feed"
	if k.LiveFeed {
		feed = "with the live feed"
	}
	limits := fmt.Sprintf("Limits: %d requests a day, %d a minute, at most %d at once, %s.", k.PerDay, k.PerMinute, k.Burst, feed)
	var subject string
	var paragraphs []string
	switch what {
	case apiKeyApprove:
		subject = "Your API key was approved: " + name
		paragraphs = []string{"Your request for the API key " + name + " was approved. Create the key on your account page.", limits}
	case apiKeyLimits:
		subject = "The limits of your API key changed: " + name
		paragraphs = []string{"An admin changed the limits of your API key " + name + ". The key itself stays the same.", limits}
	case apiKeyReject:
		subject = "Your API key request was rejected: " + name
		paragraphs = []string{"Your request for the API key " + name + " was rejected."}
	case apiKeyRevoke:
		subject = "Your API key was revoked: " + name
		paragraphs = []string{"Your API key " + name + " was revoked. It no longer gives access."}
	}
	return a.render(u.Email, u.DisplayName, apiKeyDecisionPurpose, mailContent{
		subject:     subject,
		greeting:    "Hello " + u.DisplayName + ",",
		paragraphs:  paragraphs,
		quote:       mailQuote{title: "Note from the admin", lines: filledLines(k.Note)},
		actionLabel: "Your API keys", actionURL: a.set.baseURL.String() + "/#/account?tab=api",
	})
}
