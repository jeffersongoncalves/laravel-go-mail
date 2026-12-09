package laravelmail

// Totals and rates (PHP MailStats) and per-campaign reports by mail tag (PHP CampaignReport and
// CampaignStats).
//
// ponytail: rows are aggregated in Go, not with GROUP BY; fine for reports over days or weeks.
// Move the hot paths to SQL aggregates if the period holds millions of logs.

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"time"
	"uuid"

	"go.laravel.com/model"
)

// Percent is count / of in percent, two decimals; 0 when of is 0.
func Percent(count, of int64) float64 {
	if of == 0 {
		return 0
	}
	return math.Round(float64(count)/float64(of)*100*100) / 100
}

// MailStats are totals for a period, by the logs' created_at.
type MailStats struct {
	From, To time.Time
}

// DailyStats is one row of MailStats.Daily.
type DailyStats struct {
	Date                                 string // YYYY-MM-DD (UTC)
	Sent, Delivered, Bounced, Complained int64
}

// LastDays is the stats of the last days days.
func LastDays(days int) MailStats {
	to := time.Now()
	return MailStats{From: to.AddDate(0, 0, -days), To: to}
}

func (s MailStats) logs() *model.Builder[MailLog] {
	return model.Query[MailLog]().WhereBetween("created_at", s.From, s.To)
}

// Sent counts the logs that aren't pending.
func (s MailStats) Sent(ctx context.Context) (int64, error) {
	return wide(s.logs().WhereNe("status", StatusPending).Count(ctx))
}

func (s MailStats) Delivered(ctx context.Context) (int64, error) {
	return wide(s.logs().WhereEq("status", StatusDelivered).Count(ctx))
}

func (s MailStats) Bounced(ctx context.Context) (int64, error) {
	return wide(s.logs().WhereEq("status", StatusBounced).Count(ctx))
}

func (s MailStats) Complained(ctx context.Context) (int64, error) {
	return wide(s.logs().WhereEq("status", StatusComplained).Count(ctx))
}

func (s MailStats) distinct(ctx context.Context, kind EventType) (int64, error) {
	return wide(model.Query[MailTrackingEvent]().WhereEq("type", kind).WhereBetween("created_at", s.From, s.To).
		CountDistinct(ctx, "mail_log_id"))
}

// Opened counts the emails with at least one open in the period.
func (s MailStats) Opened(ctx context.Context) (int64, error) { return s.distinct(ctx, EventOpened) }

// Clicked counts the emails with at least one click in the period.
func (s MailStats) Clicked(ctx context.Context) (int64, error) { return s.distinct(ctx, EventClicked) }

func (s MailStats) rate(ctx context.Context, count func(context.Context) (int64, error)) (float64, error) {
	n, err := count(ctx)
	if err != nil {
		return 0, err
	}
	sent, err := s.Sent(ctx)
	return Percent(n, sent), err
}

// DeliveryRate is delivered / sent, in percent with two decimals.
func (s MailStats) DeliveryRate(ctx context.Context) (float64, error) {
	return s.rate(ctx, s.Delivered)
}

// BounceRate is bounced / sent, in percent with two decimals.
func (s MailStats) BounceRate(ctx context.Context) (float64, error) { return s.rate(ctx, s.Bounced) }

// Daily counts per UTC day, oldest first.
func (s MailStats) Daily(ctx context.Context) ([]DailyStats, error) {
	logs, err := s.logs().Get(ctx)
	if err != nil {
		return nil, err
	}
	days := map[string]*DailyStats{}
	for _, l := range logs {
		date := l.CreatedAt.UTC().Format(time.DateOnly)
		day := days[date]
		if day == nil {
			day = &DailyStats{Date: date}
			days[date] = day
		}
		day.Sent += one(l.Status != StatusPending)
		day.Delivered += one(l.Status == StatusDelivered)
		day.Bounced += one(l.Status == StatusBounced)
		day.Complained += one(l.Status == StatusComplained)
	}
	out := []DailyStats{}
	for _, date := range slices.Sorted(maps.Keys(days)) {
		out = append(out, *days[date])
	}
	return out, nil
}

func wide(n int, err error) (int64, error) { return int64(n), err }

func one(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// LinkStats are the clicks on one link of a campaign.
type LinkStats struct {
	URL    string `json:"-"`
	Clicks int64  `json:"clicks"`
	Unique int64  `json:"unique"` // distinct emails that clicked it
}

// CampaignStats are the totals of one campaign (tag). Opens and clicks count distinct emails, so
// rates read as "% of sent emails".
type CampaignStats struct {
	Tag                                                   string
	Sent, Delivered, Bounced, Complained, Opened, Clicked int64
	Links                                                 []LinkStats // most clicked first
}

func (c CampaignStats) Rate(count int64) float64 { return Percent(count, c.Sent) }
func (c CampaignStats) DeliveryRate() float64    { return c.Rate(c.Delivered) }
func (c CampaignStats) BounceRate() float64      { return c.Rate(c.Bounced) }
func (c CampaignStats) ComplaintRate() float64   { return c.Rate(c.Complained) }
func (c CampaignStats) OpenRate() float64        { return c.Rate(c.Opened) }
func (c CampaignStats) ClickRate() float64       { return c.Rate(c.Clicked) }

// ClickToOpenRate is the clicks among the emails that were opened.
func (c CampaignStats) ClickToOpenRate() float64 { return Percent(c.Clicked, c.Opened) }

// ToMap is PHP toArray().
func (c CampaignStats) ToMap() map[string]any {
	links := map[string]any{}
	for _, l := range c.Links {
		links[l.URL] = map[string]any{"clicks": l.Clicks, "unique": l.Unique}
	}
	return map[string]any{
		"tag": c.Tag, "sent": c.Sent, "delivered": c.Delivered, "bounced": c.Bounced,
		"complained": c.Complained, "opened": c.Opened, "clicked": c.Clicked,
		"delivery_rate": c.DeliveryRate(), "bounce_rate": c.BounceRate(), "complaint_rate": c.ComplaintRate(),
		"open_rate": c.OpenRate(), "click_rate": c.ClickRate(), "click_to_open_rate": c.ClickToOpenRate(),
		"links": links,
	}
}

// CampaignReport gives per-campaign numbers. A campaign is a mail tag value (mail.Message
// Tags), recorded on the log when CampaignsEnabled. A zero From/To leaves that side open.
type CampaignReport struct {
	From, To time.Time
}

// logs are the tagged logs of the period, newest first.
func (r CampaignReport) logs(ctx context.Context) ([]MailLog, error) {
	q := model.Query[MailLog]().WhereNotNull("tags")
	if !r.From.IsZero() {
		q = q.WhereGe("created_at", r.From)
	}
	if !r.To.IsZero() {
		q = q.WhereLe("created_at", r.To)
	}
	return q.Latest("created_at").Get(ctx)
}

func tagsOf(l MailLog) []string {
	if l.Tags == nil {
		return nil
	}
	return l.Tags.V
}

// Tags returns every tag sent in the period, most recent campaigns first.
func (r CampaignReport) Tags(ctx context.Context) ([]string, error) {
	logs, err := r.logs(ctx)
	tags := []string{}
	for _, l := range logs {
		for _, tag := range tagsOf(l) {
			if !slices.Contains(tags, tag) {
				tags = append(tags, tag)
			}
		}
	}
	return tags, err
}

// Stats returns the numbers of one tag.
func (r CampaignReport) Stats(ctx context.Context, tag string) (CampaignStats, error) {
	all, err := r.logs(ctx)
	if err != nil {
		return CampaignStats{}, err
	}
	s := CampaignStats{Tag: tag, Links: []LinkStats{}}
	var ids []uuid.UUID
	for _, l := range all {
		if !slices.Contains(tagsOf(l), tag) {
			continue
		}
		ids = append(ids, l.ID)
		s.Sent += one(l.Status != StatusPending)
		s.Delivered += one(l.Status == StatusDelivered)
		s.Bounced += one(l.Status == StatusBounced)
		s.Complained += one(l.Status == StatusComplained)
	}
	if len(ids) == 0 {
		return s, nil
	}
	// ponytail: one IN (...) with every log id; chunk it if a campaign passes ~30k emails.
	events, err := model.Query[MailTrackingEvent]().WhereIn("mail_log_id", ids).
		WhereIn("type", []EventType{EventOpened, EventClicked}).Get(ctx)
	if err != nil {
		return s, err
	}
	opened, clicked := map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	links := map[string]*LinkStats{}
	unique := map[string]map[uuid.UUID]bool{}
	for _, e := range events {
		if e.Type == EventOpened {
			opened[e.MailLogID] = true
			continue
		}
		clicked[e.MailLogID] = true
		if e.URL == nil {
			continue
		}
		if links[*e.URL] == nil {
			links[*e.URL], unique[*e.URL] = &LinkStats{URL: *e.URL}, map[uuid.UUID]bool{}
		}
		links[*e.URL].Clicks++
		unique[*e.URL][e.MailLogID] = true
	}
	s.Opened, s.Clicked = int64(len(opened)), int64(len(clicked))
	for u, l := range links {
		l.Unique = int64(len(unique[u]))
		s.Links = append(s.Links, *l)
	}
	slices.SortFunc(s.Links, func(a, b LinkStats) int {
		return cmp.Or(cmp.Compare(b.Clicks, a.Clicks), cmp.Compare(a.URL, b.URL))
	})
	return s, nil
}

// All is Stats of every Tags.
func (r CampaignReport) All(ctx context.Context) ([]CampaignStats, error) {
	tags, err := r.Tags(ctx)
	if err != nil {
		return nil, err
	}
	var all []CampaignStats
	for _, tag := range tags {
		s, err := r.Stats(ctx, tag)
		if err != nil {
			return nil, err
		}
		all = append(all, s)
	}
	return all, nil
}
