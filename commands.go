package laravelmail

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/console"
	"go.laravel.com/model"
	"go.laravel.com/storage"
)

func ago(hours int) time.Time { return time.Now().Add(-time.Duration(hours) * time.Hour) }

func pct(rate float64) string { return strconv.FormatFloat(rate, 'f', -1, 64) + "%" }

func deleteLogs(ctx context.Context, logs []MailLog) error {
	cfg := settings(ctx)
	for _, l := range logs {
		if cfg.StoreAttachmentFiles && l.Attachments != nil {
			for _, a := range l.Attachments.V {
				if a.Path != "" && a.Disk != "" {
					if err := storage.Use(a.Disk).Delete(ctx, a.Path); err != nil {
						return err
					}
				}
			}
		}
		if err := model.Delete(ctx, &l); err != nil {
			return err
		}
	}
	return nil
}

// PruneCommand is mail:prune [--days=].
type PruneCommand struct{ days int }

func (*PruneCommand) Name() string { return "mail:prune" }
func (*PruneCommand) Description() string {
	return "Delete mail logs older than the configured number of days"
}
func (c *PruneCommand) Flags(flags *flag.FlagSet) {
	flags.IntVar(&c.days, "days", 0, "Number of days to keep")
}
func (c *PruneCommand) Run(ctx context.Context, out *console.Console) error {
	cfg := settings(ctx)
	if !cfg.PruneEnabled {
		out.Info("Mail log pruning is disabled.")
		return nil
	}
	if len(cfg.PrunePolicies) > 0 && c.days == 0 {
		total := 0
		for _, status := range slices.Sorted(maps.Keys(cfg.PrunePolicies)) {
			days := cfg.PrunePolicies[status]
			logs, err := model.Query[MailLog]().WhereEq("status", status).WhereLt("created_at", ago(days*24)).Get(ctx)
			if err != nil {
				return err
			}
			if len(logs) > 0 {
				if err := deleteLogs(ctx, logs); err != nil {
					return err
				}
				total += len(logs)
				out.Infof("Pruned %d '%s' mail log(s) older than %d days.", len(logs), status, days)
			}
		}
		if total == 0 {
			out.Info("No mail logs to prune.")
		}
		return nil
	}
	days := c.days
	if days == 0 {
		days = cfg.PruneOlderThanDays
	}
	logs, err := model.Query[MailLog]().WhereLt("created_at", ago(days*24)).Get(ctx)
	if err != nil {
		return err
	}
	if len(logs) == 0 {
		out.Info("No mail logs to prune.")
		return nil
	}
	if err := deleteLogs(ctx, logs); err != nil {
		return err
	}
	out.Infof("Pruned %d mail log(s) older than %d days.", len(logs), days)
	return nil
}

// UnsuppressCommand is mail:unsuppress <email>.
type UnsuppressCommand struct{}

func (*UnsuppressCommand) Name() string { return "mail:unsuppress" }
func (*UnsuppressCommand) Description() string {
	return "Remove an email address from the suppression list"
}
func (*UnsuppressCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "email", Description: "The email address to unsuppress", Required: true}}
}
func (*UnsuppressCommand) Run(ctx context.Context, out *console.Console) error {
	email := out.Args[0]
	n, err := model.Query[MailSuppression]().WhereEq("email", email).Delete(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		out.Warnf("Email %s was not found in the suppression list.", email)
	} else {
		out.Infof("Removed %s from the suppression list.", email)
	}
	return nil
}

// RetryCommand is mail:retry [--status=failed] [--hours=24] [--limit=100].
type RetryCommand struct {
	status       string
	hours, limit int
}

func (*RetryCommand) Name() string        { return "mail:retry" }
func (*RetryCommand) Description() string { return "Retry sending failed or soft-bounced emails" }
func (c *RetryCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&c.status, "status", "failed", "Status to retry (failed or bounced)")
	flags.IntVar(&c.hours, "hours", 24, "Only retry emails from the last N hours")
	flags.IntVar(&c.limit, "limit", 100, "Maximum number of emails to retry")
}
func (c *RetryCommand) Run(ctx context.Context, out *console.Console) error {
	if !settings(ctx).RetryEnabled {
		out.Info("Mail retry is disabled.")
		return nil
	}
	status := StatusFailed
	if c.status == "bounced" {
		status = StatusBounced
	}
	logs, err := model.Query[MailLog]().WhereEq("status", status).WhereGe("created_at", ago(c.hours)).Limit(c.limit).Get(ctx)
	if err != nil {
		return err
	}
	if len(logs) == 0 {
		out.Info("No emails to retry.")
		return nil
	}
	retried, skipped := 0, 0
	for _, l := range logs {
		if status == StatusBounced {
			latest, err := first(ctx, model.Query[MailTrackingEvent]().WhereEq("mail_log_id", l.ID).
				WhereEq("type", EventBounced).Latest("created_at"))
			if err != nil {
				return err
			}
			if latest != nil && latest.IsHardBounce() {
				skipped++
				continue
			}
		}
		ok, err := Retry(ctx, &l)
		if err != nil {
			return err
		}
		if ok {
			retried++
		} else {
			skipped++
		}
	}
	out.Infof("Retried %d email(s), skipped %d.", retried, skipped)
	return nil
}

// SendTestCommand is mail:send-test <key> <email> [--locale=] [--data=<json>].
type SendTestCommand struct{ locale, data string }

func (*SendTestCommand) Name() string        { return "mail:send-test" }
func (*SendTestCommand) Description() string { return "Send a test email using a mail template" }
func (c *SendTestCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&c.locale, "locale", "", "Locale for the template")
	flags.StringVar(&c.data, "data", "", "JSON-encoded data for template variables")
}
func (*SendTestCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "key", Description: "The template key", Required: true},
		{Name: "email", Description: "Recipient email address", Required: true},
	}
}
func (c *SendTestCommand) Run(ctx context.Context, out *console.Console) error {
	key, email := out.Args[0], out.Args[1]
	data := map[string]any{}
	if c.data != "" {
		_ = json.Unmarshal([]byte(c.data), &data)
	}
	t, err := FindActiveTemplate(ctx, key)
	if err != nil {
		return err
	}
	if t == nil {
		message := fmt.Sprintf("Template with key '%s' not found or inactive.", key)
		out.Error(message)
		return errors.New(message)
	}
	for name, example := range t.ExampleData() {
		if _, ok := data[name]; !ok {
			data[name] = example
		}
	}
	if _, err := SendTemplate(ctx, key, email, data, c.locale); err != nil {
		return err
	}
	out.Infof("Test email sent to %s using template '%s'.", email, key)
	return nil
}

// ListTemplatesCommand is mail:templates.
type ListTemplatesCommand struct{}

func (*ListTemplatesCommand) Name() string        { return "mail:templates" }
func (*ListTemplatesCommand) Description() string { return "List all mail templates" }
func (*ListTemplatesCommand) Run(ctx context.Context, out *console.Console) error {
	templates, err := model.Query[MailTemplate]().OrderBy("key").Get(ctx)
	if err != nil {
		return err
	}
	if len(templates) == 0 {
		out.Info("No templates found.")
		return nil
	}
	var rows [][]string
	for _, t := range templates {
		versions, err := model.Query[MailTemplateVersion]().WhereEq("mail_template_id", t.ID).Count(ctx)
		if err != nil {
			return err
		}
		active := "No"
		if t.Active() {
			active = "Yes"
		}
		rows = append(rows, []string{t.Key, t.Name, active, strings.Join(t.Subject.Locales(), ", "),
			strconv.Itoa(versions), t.UpdatedAt.Format("2006-01-02 15:04")})
	}
	out.Table([]string{"Key", "Name", "Active", "Locales", "Versions", "Last Updated"}, rows)
	return nil
}

// StatsCommand is mail:stats [--days=7].
type StatsCommand struct{ days int }

func (*StatsCommand) Name() string        { return "mail:stats" }
func (*StatsCommand) Description() string { return "Show email statistics" }
func (c *StatsCommand) Flags(flags *flag.FlagSet) {
	flags.IntVar(&c.days, "days", 7, "Number of days to show stats for")
}
func (c *StatsCommand) Run(ctx context.Context, out *console.Console) error {
	s := LastDays(c.days)
	var counts [6]int64
	for i, count := range []func(context.Context) (int64, error){s.Sent, s.Delivered, s.Bounced, s.Complained, s.Opened, s.Clicked} {
		n, err := count(ctx)
		if err != nil {
			return err
		}
		counts[i] = n
	}
	sent := counts[0]
	ofSent := func(n int64) string {
		if sent == 0 {
			return "0%"
		}
		return pct(Percent(n, sent))
	}
	n := func(i int) string { return strconv.FormatInt(counts[i], 10) }
	out.Infof("Mail statistics for the last %d days:", c.days)
	out.Table([]string{"Metric", "Count", "Rate"}, [][]string{
		{"Sent", n(0), "-"},
		{"Delivered", n(1), pct(Percent(counts[1], sent))},
		{"Bounced", n(2), pct(Percent(counts[2], sent))},
		{"Complained", n(3), ofSent(counts[3])},
		{"Opened", n(4), ofSent(counts[4])},
		{"Clicked", n(5), ofSent(counts[5])},
	})
	return nil
}

// CampaignCommand is mail:campaign [tag] [--days=30] [--links=10].
type CampaignCommand struct{ days, links int }

func (*CampaignCommand) Name() string { return "mail:campaign" }
func (*CampaignCommand) Description() string {
	return "Show delivery, open and click rates per campaign (mail tag)"
}
func (c *CampaignCommand) Flags(flags *flag.FlagSet) {
	flags.IntVar(&c.days, "days", 30, "Only emails sent in the last N days (0 = all time)")
	flags.IntVar(&c.links, "links", 10, "How many links to list")
}
func (*CampaignCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "tag", Description: "Show one campaign in detail, with its most clicked links"}}
}
func (c *CampaignCommand) Run(ctx context.Context, out *console.Console) error {
	if !settings(ctx).CampaignsEnabled {
		out.Warn("Campaign tracking is off: set LARAVEL_MAIL_CAMPAIGNS_ENABLED=true.")
	}
	var report CampaignReport
	if c.days > 0 {
		report.From = ago(c.days * 24)
	}
	if len(out.Args) == 0 {
		campaigns, err := report.All(ctx)
		if err != nil {
			return err
		}
		if len(campaigns) == 0 {
			out.Info("No tagged emails in this period.")
			return nil
		}
		var rows [][]string
		for _, s := range campaigns {
			rows = append(rows, []string{s.Tag, strconv.FormatInt(s.Sent, 10), pct(s.DeliveryRate()), pct(s.OpenRate()),
				pct(s.ClickRate()), pct(s.BounceRate()), pct(s.ComplaintRate())})
		}
		out.Table([]string{"Campaign", "Sent", "Delivered", "Opened", "Clicked", "Bounced", "Complained"}, rows)
		return nil
	}
	tag := out.Args[0]
	s, err := report.Stats(ctx, tag)
	if err != nil {
		return err
	}
	n := func(v int64) string { return strconv.FormatInt(v, 10) }
	out.Infof("Campaign %q", tag)
	out.Table([]string{"Metric", "Count", "Rate"}, [][]string{
		{"Sent", n(s.Sent), "-"},
		{"Delivered", n(s.Delivered), pct(s.DeliveryRate())},
		{"Opened", n(s.Opened), pct(s.OpenRate())},
		{"Clicked", n(s.Clicked), pct(s.ClickRate())},
		{"Click-to-open", "-", pct(s.ClickToOpenRate())},
		{"Bounced", n(s.Bounced), pct(s.BounceRate())},
		{"Complained", n(s.Complained), pct(s.ComplaintRate())},
	})
	if len(s.Links) > 0 {
		var rows [][]string
		for _, l := range s.Links[:min(len(s.Links), max(c.links, 1))] {
			rows = append(rows, []string{l.URL, n(l.Clicks), n(l.Unique)})
		}
		out.Table([]string{"Link", "Clicks", "Unique"}, rows)
	}
	return nil
}
