package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const apiKeysHelp = `Threadify API key commands

  threadify api-keys list [--json]
  threadify api-keys create [name] [--name NAME]
                            [--ttl TTL | --expires-in DAYS | --expires-at DATE_OR_RFC3339]
                            [--service-account ID_OR_NAME | --new-service-account]
                            [--role ROLE] [--team <slug>] [--json]
  threadify api-keys revoke <id> [--yes] [--json]
  threadify api-keys roles [--json]

TTL examples:
  (omit --ttl)   Never expires
  --ttl never    Never expires (same as --ttl none or --ttl 0)
  --ttl 30d      Expires in 30 days (also 90d, 180d, 365d, 1y)
  --ttl 2h       Expires in 2 hours (Go durations: 30m, 12h, 48h)
  --expires-in 90
  --expires-at 2027-01-31   End of day in local time (or RFC3339 timestamp)

Requires Engine permission apikey.read / apikey.create / apikey.delete.
`

type apiKeyInfoDTO struct {
	ID               string  `json:"id"`
	CompanyID        string  `json:"company_id"`
	KeyPrefix        string  `json:"key_prefix"`
	Name             string  `json:"name"`
	UserID           *string `json:"user_id,omitempty"`
	ServiceAccountID *string `json:"service_account_id,omitempty"`
	LastUsedAt       *string `json:"last_used_at,omitempty"`
	ExpiresAt        *string `json:"expires_at,omitempty"`
	RevokedAt        *string `json:"revoked_at,omitempty"`
	CreatedAt        string  `json:"created_at"`
}

type serviceAccountDTO struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	IsActive bool   `json:"is_active"`
	TeamID   string `json:"team_id"`
}

type apiKeyCreateFlags struct {
	name              string
	ttl               string
	expiresIn         int
	expiresAt         string
	serviceAccount    string
	newServiceAccount bool
	role              string
	team              string
}

func runAPIKeysCommand(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	if isHelpAction(action) {
		return writeWrappedHelp(out, apiKeysHelp)
	}
	switch action {
	case "list":
		return apiKeysListCmd(ctx, args, out, stderr)
	case "create":
		return apiKeysCreateCmd(ctx, args, out, stderr)
	case "revoke":
		return apiKeysRevokeCmd(ctx, args, in, out, stderr)
	case "roles":
		return apiKeysRolesCmd(ctx, args, out, stderr)
	default:
		return fmt.Errorf("unknown api-keys subcommand %q; run `threadify api-keys help`", action)
	}
}

func newAPIKeyFlagSet(action string, stderr io.Writer) (*flag.FlagSet, *clientFlags, *bool) {
	f := flag.NewFlagSet("threadify api-keys "+action, flag.ContinueOnError)
	f.SetOutput(stderr)
	var cf clientFlags
	addClientFlags(f, &cf)
	jsonOut := f.Bool("json", false, "output JSON")
	f.Usage = func() { fmt.Fprint(stderr, apiKeysHelp) }
	return f, &cf, jsonOut
}

func parseAPIKeyFlags(f *flag.FlagSet, args []string, cf *clientFlags) (bool, error) {
	reordered, err := reorderRuleFlags(f, args)
	if err != nil {
		return false, err
	}
	if err := f.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return true, nil
		}
		return false, err
	}
	if cf.timeout <= 0 {
		return false, fmt.Errorf("timeout must be positive")
	}
	return false, nil
}

func apiKeysCreateCmd(ctx context.Context, args []string, out, stderr io.Writer) error {
	f, cf, jsonOut := newAPIKeyFlagSet("create", stderr)
	var fl apiKeyCreateFlags
	f.StringVar(&fl.name, "name", "", "API key name")
	f.StringVar(&fl.ttl, "ttl", "", "TTL (never, 30d, 90d, 180d, 365d, 1y, 2h, 30m)")
	f.IntVar(&fl.expiresIn, "expires-in", 0, "expiry in days")
	f.StringVar(&fl.expiresAt, "expires-at", "", "expiry date (YYYY-MM-DD) or RFC3339 timestamp")
	f.StringVar(&fl.serviceAccount, "service-account", "", "existing service account ID or name")
	f.BoolVar(&fl.newServiceAccount, "new-service-account", false, "create a new service account for this key")
	f.StringVar(&fl.role, "role", "", "role for the new service account (default standard_service)")
	f.StringVar(&fl.team, "team", "", "team slug or ID for the new service account")
	if showedHelp, err := parseAPIKeyFlags(f, args, cf); err != nil || showedHelp {
		return err
	}
	seen := collectVisitedFlags(f)
	name, err := pickSingleTarget(f, fl.name, "API key name")
	if err != nil {
		return err
	}
	fl.name = name
	c, err := resolveClient(*cf)
	if err != nil {
		return err
	}
	return executeCreateAPIKey(ctx, c, fl, seen, *jsonOut, out)
}

func executeCreateAPIKey(ctx context.Context, c client, fl apiKeyCreateFlags, seen map[string]bool, jsonOut bool, out io.Writer) error {
	payload, err := buildCreateAPIKeyPayload(ctx, c, fl, seen)
	if err != nil {
		return err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	raw, err := c.request(ctx, "POST", "/v1/api-keys", "application/json", body)
	if err != nil {
		return formatPermissionError(err)
	}
	if jsonOut {
		return printRawJSON(out, raw)
	}
	var res struct {
		Key    string        `json:"key"`
		APIKey apiKeyInfoDTO `json:"api_key"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	fmt.Fprintf(out, "Created API key %q (%s)\n", res.APIKey.Name, shortID(res.APIKey.ID))
	writeTable(out, nil, [][]string{
		{"  Key", res.Key},
		{"  Expires", formatAPIKeyExpiry(res.APIKey.ExpiresAt)},
	})
	fmt.Fprintln(out, "Copy this key now — it won't be shown again.")
	return nil
}

func buildCreateAPIKeyPayload(ctx context.Context, c client, fl apiKeyCreateFlags, seen map[string]bool) (map[string]any, error) {
	payload := map[string]any{"name": fl.name}
	if err := applyAPIKeyExpiryFlags(payload, fl, seen); err != nil {
		return nil, err
	}
	if err := applyAPIKeyServiceAccountFlags(ctx, c, payload, fl); err != nil {
		return nil, err
	}
	return payload, nil
}

func applyAPIKeyExpiryFlags(payload map[string]any, fl apiKeyCreateFlags, seen map[string]bool) error {
	count := 0
	for _, flagName := range []string{"ttl", "expires-in", "expires-at"} {
		if seen[flagName] {
			count++
		}
	}
	if count > 1 {
		return fmt.Errorf("choose only one of --ttl, --expires-in, or --expires-at")
	}
	if seen["ttl"] {
		return applyAPIKeyTTL(payload, fl.ttl, time.Now().UTC())
	}
	if seen["expires-in"] {
		if fl.expiresIn <= 0 {
			return fmt.Errorf("--expires-in must be a positive number of days")
		}
		payload["expires_in"] = fl.expiresIn
		return nil
	}
	if seen["expires-at"] {
		return applyAPIKeyExpiresAt(payload, fl.expiresAt, time.Now())
	}
	return nil
}

func applyAPIKeyTTL(payload map[string]any, raw string, now time.Time) error {
	v := strings.ToLower(strings.TrimSpace(raw))
	if isNoExpiryTTL(v) {
		return nil
	}
	if days, ok, err := parseDayOrYearTTL(v, raw); ok || err != nil {
		if err != nil {
			return err
		}
		payload["expires_in"] = days
		return nil
	}
	dur, err := time.ParseDuration(v)
	if err != nil || dur <= 0 {
		return fmt.Errorf("invalid --ttl %q: use never, 30d, 90d, 1y, or a Go duration like 2h or 30m", raw)
	}
	payload["expires_at"] = now.UTC().Add(dur).Format(time.RFC3339)
	return nil
}

func isNoExpiryTTL(v string) bool {
	return v == "" || v == "never" || v == "none" || v == "0"
}

func parseDayOrYearTTL(v, raw string) (int, bool, error) {
	if v == "1y" {
		return 365, true, nil
	}
	if !strings.HasSuffix(v, "d") {
		return 0, false, nil
	}
	days, err := strconv.Atoi(strings.TrimSuffix(v, "d"))
	if err != nil || days <= 0 {
		return 0, true, fmt.Errorf("invalid --ttl %q: expected a positive number of days (e.g. 30d)", raw)
	}
	return days, true, nil
}

func applyAPIKeyExpiresAt(payload map[string]any, raw string, now time.Time) error {
	trimmed := strings.TrimSpace(raw)
	var exp time.Time
	var err error
	if len(trimmed) == 10 && trimmed[4] == '-' && trimmed[7] == '-' {
		d, perr := time.ParseInLocation("2006-01-02", trimmed, now.Location())
		if perr != nil {
			return fmt.Errorf("invalid --expires-at date %q: expected YYYY-MM-DD or RFC3339", raw)
		}
		exp = time.Date(d.Year(), d.Month(), d.Day(), 23, 59, 59, 999000000, now.Location()).UTC()
	} else {
		exp, err = time.Parse(time.RFC3339Nano, trimmed)
		if err != nil {
			return fmt.Errorf("invalid --expires-at %q: expected YYYY-MM-DD or RFC3339 timestamp", raw)
		}
		exp = exp.UTC()
	}
	if !exp.After(now.UTC()) {
		return fmt.Errorf("expiry date must be in the future")
	}
	payload["expires_at"] = exp.Format(time.RFC3339Nano)
	return nil
}

func applyAPIKeyServiceAccountFlags(ctx context.Context, c client, payload map[string]any, fl apiKeyCreateFlags) error {
	if strings.TrimSpace(fl.serviceAccount) != "" {
		if fl.newServiceAccount || strings.TrimSpace(fl.role) != "" || strings.TrimSpace(fl.team) != "" {
			return fmt.Errorf("--service-account cannot be combined with --new-service-account, --role, or --team")
		}
		saID, err := resolveServiceAccountID(ctx, c, fl.serviceAccount)
		if err != nil {
			return err
		}
		payload["service_account_id"] = saID
		payload["create_service_account"] = false
		return nil
	}
	role := strings.TrimSpace(fl.role)
	if role == "" {
		role = "standard_service"
	}
	payload["create_service_account"] = true
	payload["service_account_role"] = role
	if strings.TrimSpace(fl.team) != "" {
		teamID, err := resolveActiveTeamID(ctx, c, fl.team)
		if err != nil {
			return err
		}
		payload["team_id"] = teamID
	}
	return nil
}

func fetchServiceAccountsList(ctx context.Context, c client) ([]serviceAccountDTO, error) {
	raw, err := c.readDocument(ctx, `query { serviceAccounts }`, "serviceAccounts", nil)
	if err != nil {
		return nil, formatPermissionError(err)
	}
	var doc struct {
		ServiceAccounts []serviceAccountDTO `json:"service_accounts"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return doc.ServiceAccounts, nil
}

func resolveServiceAccountID(ctx context.Context, c client, ref string) (string, error) {
	trimmed := strings.TrimSpace(ref)
	if isUUIDLike(trimmed) {
		return trimmed, nil
	}
	accounts, err := fetchServiceAccountsList(ctx, c)
	if err != nil {
		return "", err
	}
	var exact, ci []serviceAccountDTO
	for _, sa := range accounts {
		if !sa.IsActive {
			continue
		}
		if sa.Name == trimmed {
			exact = append(exact, sa)
		} else if strings.EqualFold(sa.Name, trimmed) {
			ci = append(ci, sa)
		}
	}
	return pickUniqueServiceAccount(trimmed, exact, ci)
}

func pickUniqueServiceAccount(ref string, exact, ci []serviceAccountDTO) (string, error) {
	matches := exact
	if len(matches) == 0 {
		matches = ci
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("no active service account named %q found", ref)
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("multiple active service accounts named %q; pass its ID instead", ref)
	}
	return matches[0].ID, nil
}

func resolveActiveTeamID(ctx context.Context, c client, ref string) (string, error) {
	trimmed := strings.TrimSpace(ref)
	if isUUIDLike(trimmed) {
		return trimmed, nil
	}
	raw, err := c.graphql(ctx, teamsListQuery, map[string]any{"includeDeleted": false})
	if err != nil {
		return "", formatPermissionError(err)
	}
	var data struct {
		Teams []teamDTO `json:"teams"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", err
	}
	for _, t := range data.Teams {
		if !t.Deleted && (t.Slug == trimmed || t.ID == trimmed) {
			return t.ID, nil
		}
	}
	return "", fmt.Errorf("team %q not found", trimmed)
}

func apiKeysListCmd(ctx context.Context, args []string, out, stderr io.Writer) error {
	f, cf, jsonOut := newAPIKeyFlagSet("list", stderr)
	if showedHelp, err := parseAPIKeyFlags(f, args, cf); err != nil || showedHelp {
		return err
	}
	if f.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; run `threadify api-keys help`", f.Arg(0))
	}
	c, err := resolveClient(*cf)
	if err != nil {
		return err
	}
	raw, err := c.readDocument(ctx, `query { apiKeys }`, "apiKeys", nil)
	if err != nil {
		return formatPermissionError(err)
	}
	var doc struct {
		APIKeys []apiKeyInfoDTO `json:"api_keys"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	keys := doc.APIKeys
	if keys == nil {
		keys = []apiKeyInfoDTO{}
	}
	if *jsonOut {
		return encodeJSON(out, map[string]any{"api_keys": keys})
	}
	if len(keys) == 0 {
		fmt.Fprintln(out, "No API keys found.")
		return nil
	}
	saNames := loadServiceAccountNamesBestEffort(ctx, c)
	printAPIKeysTable(out, keys, saNames)
	return nil
}

func loadServiceAccountNamesBestEffort(ctx context.Context, c client) map[string]string {
	names := map[string]string{}
	accounts, err := fetchServiceAccountsList(ctx, c)
	if err != nil {
		return names
	}
	for _, sa := range accounts {
		names[sa.ID] = sa.Name
	}
	return names
}

func printAPIKeysTable(out io.Writer, keys []apiKeyInfoDTO, saNames map[string]string) {
	rows := make([][]string, 0, len(keys))
	for _, k := range keys {
		acct := "-"
		if k.ServiceAccountID != nil && *k.ServiceAccountID != "" {
			if n, ok := saNames[*k.ServiceAccountID]; ok {
				acct = n
			} else {
				acct = shortID(*k.ServiceAccountID)
			}
		}
		exp := formatAPIKeyRowExpiry(k)
		rows = append(rows, []string{shortID(k.ID), k.Name, k.KeyPrefix + "...", acct, exp, whenText(derefStrPtr(k.LastUsedAt))})
	}
	writeTable(out, []string{"ID", "NAME", "KEY", "ACCOUNT", "EXPIRES", "LAST USED"}, rows)
}

func formatAPIKeyRowExpiry(k apiKeyInfoDTO) string {
	if k.RevokedAt != nil && *k.RevokedAt != "" {
		return "revoked"
	}
	if k.ExpiresAt == nil || *k.ExpiresAt == "" {
		return "never"
	}
	return whenText(*k.ExpiresAt)
}

func formatAPIKeyExpiry(exp *string) string {
	if exp == nil || strings.TrimSpace(*exp) == "" {
		return "Never"
	}
	t, err := time.Parse(time.RFC3339Nano, *exp)
	if err != nil {
		return *exp
	}
	return t.Local().Format("2006-01-02 15:04 MST")
}

func apiKeysRevokeCmd(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	f, cf, jsonOut := newAPIKeyFlagSet("revoke", stderr)
	idFlag := f.String("id", "", "API key ID to revoke")
	yesFlag := f.Bool("yes", false, "skip revoke confirmation prompt")
	f.BoolVar(yesFlag, "y", false, "skip revoke confirmation prompt")
	if showedHelp, err := parseAPIKeyFlags(f, args, cf); err != nil || showedHelp {
		return err
	}
	id, err := pickSingleTarget(f, *idFlag, "API key ID")
	if err != nil {
		return err
	}
	c, err := resolveClient(*cf)
	if err != nil {
		return err
	}
	prompt := fmt.Sprintf("Revoke API key %s? This cannot be undone.", id)
	if err := confirmAction(prompt, "revoke cancelled", *yesFlag, *jsonOut, in, out); err != nil {
		return err
	}
	raw, err := c.request(ctx, "DELETE", "/v1/api-keys/"+url.PathEscape(id), "application/json", nil)
	if err != nil {
		return formatPermissionError(err)
	}
	if *jsonOut {
		return printRawJSON(out, raw)
	}
	fmt.Fprintf(out, "Revoked API key %s\n", shortID(id))
	return nil
}

func apiKeysRolesCmd(ctx context.Context, args []string, out, stderr io.Writer) error {
	f, cf, jsonOut := newAPIKeyFlagSet("roles", stderr)
	if showedHelp, err := parseAPIKeyFlags(f, args, cf); err != nil || showedHelp {
		return err
	}
	if f.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; run `threadify api-keys help`", f.Arg(0))
	}
	c, err := resolveClient(*cf)
	if err != nil {
		return err
	}
	raw, err := c.readDocument(ctx, `query { roles(level: "api_level") }`, "roles", nil)
	if err != nil {
		return formatPermissionError(err)
	}
	if *jsonOut {
		return printRawJSON(out, raw)
	}
	var doc struct {
		Roles map[string]struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"roles"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	names := make([]string, 0, len(doc.Roles))
	for k := range doc.Roles {
		names = append(names, k)
	}
	sort.Strings(names)
	rows := make([][]string, 0, len(names))
	for _, k := range names {
		rows = append(rows, []string{k, doc.Roles[k].Name, doc.Roles[k].Description})
	}
	writeTable(out, []string{"ROLE", "NAME", "DESCRIPTION"}, rows)
	return nil
}

func collectVisitedFlags(f *flag.FlagSet) map[string]bool {
	seen := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { seen[fl.Name] = true })
	return seen
}

func pickSingleTarget(f *flag.FlagSet, flagVal, label string) (string, error) {
	if flagVal != "" && f.NArg() > 0 {
		return "", fmt.Errorf("pass %s either positionally or with a flag, not both", label)
	}
	if flagVal != "" {
		return strings.TrimSpace(flagVal), nil
	}
	if f.NArg() > 1 {
		return "", fmt.Errorf("unexpected argument %q", f.Arg(1))
	}
	if f.NArg() == 1 {
		return strings.TrimSpace(f.Arg(0)), nil
	}
	return "", fmt.Errorf("%s is required", label)
}

func derefStrPtr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
