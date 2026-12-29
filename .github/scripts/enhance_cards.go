package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const graphqlURL = "https://api.github.com/graphql"

var paletteReplacements = [][2]string{
	{"#0d1117", "#141211"},
	{"#2e343b", "#2C2825"},
	{"#0366d6", "#D5C4B4"},
	{"#8b949e", "#D5C4B4"},
	{"#77909c", "#EBE4DC"},
	{"#40c463", "#D5C4B4"},
}

var extToLang = map[string]string{
	".go":         "Go",
	".ts":         "TypeScript",
	".tsx":        "TypeScript",
	".mts":        "TypeScript",
	".cts":        "TypeScript",
	".js":         "JavaScript",
	".jsx":        "JavaScript",
	".mjs":        "JavaScript",
	".cjs":        "JavaScript",
	".svelte":     "Svelte",
	".py":         "Python",
	".pyw":        "Python",
	".java":       "Java",
	".css":        "CSS",
	".scss":       "CSS",
	".sass":       "CSS",
	".less":       "CSS",
	".html":       "HTML",
	".htm":        "HTML",
	".sh":         "Shell",
	".bash":       "Shell",
	".zsh":        "Shell",
	".sql":        "PLpgSQL",
	".pgsql":      "PLpgSQL",
	".rs":         "Rust",
	".c":          "C",
	".h":          "C",
	".cpp":        "C++",
	".cc":         "C++",
	".cxx":        "C++",
	".hpp":        "C++",
	".hh":         "C++",
	".hxx":        "C++",
	".cs":         "C#",
	".rb":         "Ruby",
	".php":        "PHP",
	".kt":         "Kotlin",
	".kts":        "Kotlin",
	".swift":      "Swift",
	".dart":       "Dart",
	".vue":        "Vue",
	".lua":        "Lua",
	".zig":        "Zig",
	".glsl":       "GLSL",
	".vert":       "GLSL",
	".frag":       "GLSL",
	".dockerfile": "Dockerfile",
}

var defaultLangColors = map[string]string{
	"Go":         "#00ADD8",
	"TypeScript": "#3178c6",
	"JavaScript": "#f1e05a",
	"Svelte":     "#ff3e00",
	"Python":     "#3572A5",
	"Java":       "#b07219",
	"CSS":        "#663399",
	"HTML":       "#e34c26",
	"Shell":      "#89e051",
	"PLpgSQL":    "#336790",
	"Rust":       "#dea584",
	"C":          "#555555",
	"C++":        "#f34b7d",
	"C#":         "#178600",
	"Ruby":       "#701516",
	"PHP":        "#4F5D95",
	"Kotlin":     "#A97BFF",
	"Swift":      "#F05138",
	"Dart":       "#00B4AB",
	"Vue":        "#41b883",
	"Lua":        "#000080",
	"Zig":        "#ec915c",
	"GLSL":       "#5686a5",
	"Dockerfile": "#384d54",
}

var ignoredPathSegments = []string{
	"node_modules",
	"dist",
	"build",
	"vendor",
	".svelte-kit",
	"target",
	"__pycache__",
}

var ignoredPathSuffixes = []string{
	".min.js",
	".min.css",
	".d.ts",
	".map",
}

type langNode struct {
	Name  string `json:"name"`
	Color string `json:"color"`
}

type langEdge struct {
	Size int      `json:"size"`
	Node langNode `json:"node"`
}

type repoNode struct {
	NameWithOwner  string `json:"nameWithOwner"`
	IsFork         bool   `json:"isFork"`
	StargazerCount int    `json:"stargazerCount"`
	Languages      struct {
		Edges []langEdge `json:"edges"`
	} `json:"languages"`
}

type pageInfo struct {
	HasNextPage bool    `json:"hasNextPage"`
	EndCursor   *string `json:"endCursor"`
}

type calendarDay struct {
	Date              string `json:"date"`
	ContributionCount int    `json:"contributionCount"`
}

type langTotal struct {
	Name  string
	Value int
	Color string
}

var httpClient = &http.Client{Timeout: 30 * time.Second}

func graphqlRequest(token, query string, variables map[string]any, out any) error {
	bodyBytes, err := json.Marshal(map[string]any{
		"query":     query,
		"variables": variables,
	})
	if err != nil {
		return err
	}

	req, err := http.NewRequest(http.MethodPost, graphqlURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "hanamuramiyu-profile-cards")

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("github api status %d: %s", resp.StatusCode, string(raw))
	}

	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []any           `json:"errors"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return err
	}
	if len(envelope.Errors) > 0 {
		return fmt.Errorf("graphql errors: %v", envelope.Errors)
	}
	return json.Unmarshal(envelope.Data, out)
}

func abbreviateNumber(n int) string {
	if n < 1000 {
		return strconv.Itoa(n)
	}
	units := []struct {
		div    float64
		suffix string
	}{
		{1_000_000_000, "b"},
		{1_000_000, "m"},
		{1_000, "k"},
	}
	for _, u := range units {
		if float64(n) >= u.div {
			s := fmt.Sprintf("%.1f", float64(n)/u.div)
			s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
			return s + u.suffix
		}
	}
	return strconv.Itoa(n)
}

func fetchAllReposAndStats(token, username string) (map[string]repoNode, map[string]repoNode, int, []calendarDay, error) {
	ownAndCollab := make(map[string]repoNode)
	allRepos := make(map[string]repoNode)
	var calendarDays []calendarDay

	const repoFields = `
      nameWithOwner
      isFork
      stargazerCount
      languages(first: 20, orderBy: {field: SIZE, direction: DESC}) {
        edges {
          size
          node {
            name
            color
          }
        }
      }
    `

	var cursor *string
	for {
		var data struct {
			User struct {
				ContributionsCollection struct {
					ContributionCalendar struct {
						Weeks []struct {
							ContributionDays []calendarDay `json:"contributionDays"`
						} `json:"weeks"`
					} `json:"contributionCalendar"`
				} `json:"contributionsCollection"`
				Repositories struct {
					PageInfo pageInfo    `json:"pageInfo"`
					Nodes    []*repoNode `json:"nodes"`
				} `json:"repositories"`
			} `json:"user"`
		}

		vars := map[string]any{"login": username, "cursor": cursor}
		query := fmt.Sprintf(`
            query($login: String!, $cursor: String) {
              user(login: $login) {
                contributionsCollection {
                  contributionCalendar {
                    weeks {
                      contributionDays {
                        date
                        contributionCount
                      }
                    }
                  }
                }
                repositories(first: 100, after: $cursor, isFork: false, affiliations: [OWNER, COLLABORATOR, ORGANIZATION_MEMBER]) {
                  pageInfo { hasNextPage endCursor }
                  nodes { %s }
                }
              }
            }
        `, repoFields)

		if err := graphqlRequest(token, query, vars, &data); err != nil {
			return nil, nil, 0, nil, err
		}

		if len(calendarDays) == 0 {
			for _, w := range data.User.ContributionsCollection.ContributionCalendar.Weeks {
				calendarDays = append(calendarDays, w.ContributionDays...)
			}
			if len(calendarDays) > 90 {
				calendarDays = calendarDays[len(calendarDays)-90:]
			}
		}

		for _, node := range data.User.Repositories.Nodes {
			if node != nil {
				ownAndCollab[node.NameWithOwner] = *node
				allRepos[node.NameWithOwner] = *node
			}
		}
		if !data.User.Repositories.PageInfo.HasNextPage {
			break
		}
		cursor = data.User.Repositories.PageInfo.EndCursor
	}

	var orgLogins []string
	var orgCursor *string
	for {
		var data struct {
			Viewer struct {
				Organizations struct {
					PageInfo pageInfo `json:"pageInfo"`
					Nodes    []*struct {
						Login string `json:"login"`
					} `json:"nodes"`
				} `json:"organizations"`
			} `json:"viewer"`
		}
		query := `
            query($cursor: String) {
              viewer {
                organizations(first: 100, after: $cursor) {
                  pageInfo { hasNextPage endCursor }
                  nodes { login }
                }
              }
            }
        `
		if err := graphqlRequest(token, query, map[string]any{"cursor": orgCursor}, &data); err != nil {
			return nil, nil, 0, nil, err
		}
		for _, org := range data.Viewer.Organizations.Nodes {
			if org != nil {
				orgLogins = append(orgLogins, org.Login)
			}
		}
		if !data.Viewer.Organizations.PageInfo.HasNextPage {
			break
		}
		orgCursor = data.Viewer.Organizations.PageInfo.EndCursor
	}

	for _, orgLogin := range orgLogins {
		var rc *string
		for {
			var data struct {
				Organization struct {
					Repositories struct {
						PageInfo pageInfo    `json:"pageInfo"`
						Nodes    []*repoNode `json:"nodes"`
					} `json:"repositories"`
				} `json:"organization"`
			}
			query := fmt.Sprintf(`
                query($org: String!, $cursor: String) {
                  organization(login: $org) {
                    repositories(first: 100, after: $cursor, isFork: false) {
                      pageInfo { hasNextPage endCursor }
                      nodes { %s }
                    }
                  }
                }
            `, repoFields)
			if err := graphqlRequest(token, query, map[string]any{"org": orgLogin, "cursor": rc}, &data); err != nil {
				return nil, nil, 0, nil, err
			}
			for _, node := range data.Organization.Repositories.Nodes {
				if node != nil {
					ownAndCollab[node.NameWithOwner] = *node
					allRepos[node.NameWithOwner] = *node
				}
			}
			if !data.Organization.Repositories.PageInfo.HasNextPage {
				break
			}
			rc = data.Organization.Repositories.PageInfo.EndCursor
		}
	}

	var contribCursor *string
	contributedTotal := 0
	for {
		var data struct {
			User struct {
				RepositoriesContributedTo struct {
					TotalCount int         `json:"totalCount"`
					PageInfo   pageInfo    `json:"pageInfo"`
					Nodes      []*repoNode `json:"nodes"`
				} `json:"repositoriesContributedTo"`
			} `json:"user"`
		}
		query := fmt.Sprintf(`
            query($login: String!, $cursor: String) {
              user(login: $login) {
                repositoriesContributedTo(
                  first: 100,
                  after: $cursor,
                  includeUserRepositories: true,
                  contributionTypes: [COMMIT, ISSUE, PULL_REQUEST, REPOSITORY]
                ) {
                  totalCount
                  pageInfo { hasNextPage endCursor }
                  nodes { %s }
                }
              }
            }
        `, repoFields)
		if err := graphqlRequest(token, query, map[string]any{"login": username, "cursor": contribCursor}, &data); err != nil {
			return nil, nil, 0, nil, err
		}
		contributedTotal = data.User.RepositoriesContributedTo.TotalCount
		for _, node := range data.User.RepositoriesContributedTo.Nodes {
			if node != nil && !node.IsFork {
				allRepos[node.NameWithOwner] = *node
			}
		}
		if !data.User.RepositoriesContributedTo.PageInfo.HasNextPage {
			break
		}
		contribCursor = data.User.RepositoriesContributedTo.PageInfo.EndCursor
	}

	return ownAndCollab, allRepos, contributedTotal, calendarDays, nil
}

func classifyFile(path string) string {
	norm := strings.ReplaceAll(strings.ToLower(path), "\\", "/")
	for _, seg := range strings.Split(norm, "/") {
		for _, ignored := range ignoredPathSegments {
			if seg == ignored {
				return ""
			}
		}
	}
	for _, suffix := range ignoredPathSuffixes {
		if strings.HasSuffix(norm, suffix) {
			return ""
		}
	}
	ext := filepath.Ext(norm)
	if lang, ok := extToLang[ext]; ok {
		return lang
	}
	return ""
}

func parseAuthorEmails(raw, username string) map[string]bool {
	emails := make(map[string]bool)
	if strings.TrimSpace(raw) == "" {
		raw = "miyuhanamura@gmail.com"
	}
	for _, part := range strings.Split(raw, ",") {
		e := strings.ToLower(strings.TrimSpace(part))
		if e != "" {
			emails[e] = true
		}
	}
	if username != "" {
		emails[strings.ToLower(username)+"@users.noreply.github.com"] = true
	}
	return emails
}

func emailMatches(email string, allowed map[string]bool, username string) bool {
	e := strings.ToLower(strings.TrimSpace(email))
	if allowed[e] {
		return true
	}
	if username != "" {
		suffix := "+" + strings.ToLower(username) + "@users.noreply.github.com"
		if strings.HasSuffix(e, suffix) {
			return true
		}
	}
	return false
}

func scanRepoCommits(token, nameWithOwner, username string, allowed map[string]bool) (map[string]int, int, error) {
	dir, err := os.MkdirTemp("", "hm-repo-*")
	if err != nil {
		return nil, 0, err
	}
	defer os.RemoveAll(dir)

	auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	header := "http.https://github.com/.extraheader=AUTHORIZATION: basic " + auth
	url := "https://github.com/" + nameWithOwner + ".git"

	cloneCmd := exec.Command("git", "-c", header, "clone", "--bare", "--filter=blob:none", "--no-checkout", "--quiet", url, dir)
	cloneCmd.Dir = os.TempDir()
	cloneCmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cloneCmd.CombinedOutput(); err != nil {
		msg := strings.ReplaceAll(string(out), token, "***")
		return nil, 0, fmt.Errorf("clone %s: %v: %s", nameWithOwner, err, strings.TrimSpace(msg))
	}

	headCmd := exec.Command("git", "--git-dir="+dir, "rev-parse", "--verify", "HEAD")
	headCmd.Dir = os.TempDir()
	if err := headCmd.Run(); err != nil {
		return map[string]int{}, 0, nil
	}

	logCmd := exec.Command("git", "-c", header, "--git-dir="+dir, "log", "--no-merges", "--format=__COMMIT__%ae", "--name-only")
	logCmd.Dir = os.TempDir()
	logCmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var logStderr bytes.Buffer
	logCmd.Stderr = &logStderr
	stdout, err := logCmd.StdoutPipe()
	if err != nil {
		return nil, 0, err
	}
	if err := logCmd.Start(); err != nil {
		return nil, 0, err
	}

	counts := make(map[string]int)
	matchedCommits := 0
	var currentMatch bool
	var currentLangs map[string]bool

	flush := func() {
		if currentMatch && len(currentLangs) > 0 {
			for lang := range currentLangs {
				counts[lang]++
			}
		}
	}

	scanner := bufio.NewScanner(stdout)
	buf := make([]byte, 0, 64*1024)
	scanner.Buffer(buf, 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "__COMMIT__") {
			flush()
			email := strings.TrimPrefix(line, "__COMMIT__")
			currentMatch = emailMatches(email, allowed, username)
			if currentMatch {
				matchedCommits++
				currentLangs = make(map[string]bool)
			} else {
				currentLangs = nil
			}
			continue
		}
		if !currentMatch || line == "" {
			continue
		}
		if lang := classifyFile(line); lang != "" {
			currentLangs[lang] = true
		}
	}
	flush()
	if err := scanner.Err(); err != nil {
		_ = logCmd.Wait()
		return nil, 0, err
	}
	if err := logCmd.Wait(); err != nil {
		msg := strings.ReplaceAll(logStderr.String(), token, "***")
		return nil, 0, fmt.Errorf("log %s: %v: %s", nameWithOwner, err, strings.TrimSpace(msg))
	}
	return counts, matchedCommits, nil
}

func collectCommitLanguages(token, username string, allRepos map[string]repoNode, allowed map[string]bool) (map[string]int, int, int, int) {
	names := make([]string, 0, len(allRepos))
	for name := range allRepos {
		names = append(names, name)
	}
	sort.Strings(names)

	const workers = 6
	jobs := make(chan string, len(names))
	for _, n := range names {
		jobs <- n
	}
	close(jobs)

	var mu sync.Mutex
	totals := make(map[string]int)
	totalCommits := 0
	okCount := 0
	failCount := 0

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for name := range jobs {
				counts, matched, err := scanRepoCommits(token, name, username, allowed)
				mu.Lock()
				if err != nil {
					failCount++
					fmt.Fprintf(os.Stderr, "skip %s: %v\n", name, err)
				} else {
					okCount++
					totalCommits += matched
					for lang, c := range counts {
						totals[lang] += c
					}
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return totals, totalCommits, okCount, failCount
}

func donutArcPath(startAngle, endAngle, outerR, innerR float64) string {
	span := endAngle - startAngle
	if span >= 2*math.Pi-1e-6 {
		mid := startAngle + math.Pi
		return donutArcPath(startAngle, mid, outerR, innerR) + " " + donutArcPath(mid, startAngle+2*math.Pi-1e-6, outerR, innerR)
	}

	x0Out := outerR * math.Sin(startAngle)
	y0Out := -outerR * math.Cos(startAngle)
	x1Out := outerR * math.Sin(endAngle)
	y1Out := -outerR * math.Cos(endAngle)

	x1In := innerR * math.Sin(endAngle)
	y1In := -innerR * math.Cos(endAngle)
	x0In := innerR * math.Sin(startAngle)
	y0In := -innerR * math.Cos(startAngle)

	largeArc := 0
	if span > math.Pi {
		largeArc = 1
	}
	return fmt.Sprintf(
		"M%g,%gA%g,%g,0,%d,1,%g,%gL%g,%gA%g,%g,0,%d,0,%g,%gZ",
		x0Out, y0Out, outerR, outerR, largeArc, x1Out, y1Out,
		x1In, y1In, innerR, innerR, largeArc, x0In, y0In,
	)
}

func buildLangColors(allRepos map[string]repoNode) map[string]string {
	colors := make(map[string]string, len(defaultLangColors))
	for k, v := range defaultLangColors {
		colors[k] = v
	}
	for _, repo := range allRepos {
		for _, edge := range repo.Languages.Edges {
			if edge.Node.Name != "" && edge.Node.Color != "" {
				colors[edge.Node.Name] = edge.Node.Color
			}
		}
	}
	return colors
}

func topLanguages(totals map[string]*langTotal) []langTotal {
	list := make([]langTotal, 0, len(totals))
	for _, item := range totals {
		if item.Value > 0 {
			list = append(list, *item)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Value != list[j].Value {
			return list[i].Value > list[j].Value
		}
		return list[i].Name < list[j].Name
	})
	if len(list) > 5 {
		list = list[:5]
	}
	if len(list) == 0 {
		list = []langTotal{{Name: "None", Value: 1, Color: "#586e75"}}
	}
	return list
}

func buildDonutLanguageSVG(title string, list []langTotal) string {
	total := 0
	for _, item := range list {
		total += item.Value
	}

	var rects, texts, arcs strings.Builder
	angle := 0.0
	for i, item := range list {
		rectY := 18.0 + float64(i)*25.2
		textY := 30.0 + float64(i)*25.2
		color := html.EscapeString(item.Color)
		name := html.EscapeString(item.Name)

		fmt.Fprintf(&rects, `<rect y="%g" width="14" height="14" class="gpsc-item" style="--gpsc-i: %d; stroke-width: 1px;" fill="%s" stroke="#141211"></rect>`, rectY, i, color)
		fmt.Fprintf(&texts, `<text x="16.8" y="%g" class="gpsc-item" style="--gpsc-i: %d; fill: #EBE4DC; font-size: 14px;">%s</text>`, textY, i, name)

		nextAngle := angle + (float64(item.Value)/float64(total))*2*math.Pi
		d := donutArcPath(angle, nextAngle, 60, 35)
		fmt.Fprintf(&arcs, `<g class="arc" style="--gpsc-i: %d;"><path d="%s" style="fill: %s; stroke-width: 2px;" stroke="#141211"></path></g>`, i, d, color)
		angle = nextAngle
	}

	return `<svg xmlns="http://www.w3.org/2000/svg" width="340" height="200" viewBox="0 0 340 200">` +
		"<style>* {\n          font-family: 'Segoe UI', Ubuntu, \"Helvetica Neue\", Sans-Serif\n        }</style>" +
		`<g class="gpsc-root">` +
		`<rect x="1" y="1" rx="5" ry="5" height="99%" width="99.41176470588235%" stroke="#2C2825" stroke-width="1" fill="#141211" stroke-opacity="1"></rect>` +
		fmt.Sprintf(`<text x="30" y="40" class="gpsc-item" style="--gpsc-i: 0; font-size: 22px; fill: #D5C4B4;">%s</text>`, html.EscapeString(title)) +
		`<g transform="translate(0,40)">` +
		`<g transform="translate(40,0)">` + rects.String() + texts.String() + `</g>` +
		`<g transform="translate( 230, 80 )">` + arcs.String() + `</g>` +
		`</g></g></svg>`
}

func buildReposPerLanguageSVG(allRepos map[string]repoNode) string {
	totals := make(map[string]*langTotal)
	for _, repo := range allRepos {
		for _, edge := range repo.Languages.Edges {
			color := edge.Node.Color
			if color == "" {
				color = "#586e75"
			}
			entry, ok := totals[edge.Node.Name]
			if !ok {
				entry = &langTotal{Name: edge.Node.Name, Color: color}
				totals[edge.Node.Name] = entry
			}
			entry.Value += edge.Size
		}
	}
	return buildDonutLanguageSVG("Top Languages by Repo", topLanguages(totals))
}

func buildCommitsPerLanguageSVG(commitTotals map[string]int, colors map[string]string) (string, []langTotal) {
	totals := make(map[string]*langTotal, len(commitTotals))
	for name, count := range commitTotals {
		color := colors[name]
		if color == "" {
			color = "#586e75"
		}
		totals[name] = &langTotal{Name: name, Value: count, Color: color}
	}
	list := topLanguages(totals)
	return buildDonutLanguageSVG("Top Languages by Commit", list), list
}

func buildCommitsLast90DaysSVG(days []calendarDay) string {
	const wChart = 275.0
	const hChart = 100.0

	ymax := 0
	for _, d := range days {
		if d.ContributionCount > ymax {
			ymax = d.ContributionCount
		}
	}
	if ymax == 0 {
		ymax = 1
	}

	var step int
	switch {
	case ymax <= 20:
		step = 5
	case ymax <= 50:
		step = 10
	case ymax <= 100:
		step = 20
	default:
		step = 50
	}
	ymaxNice := ((ymax + step - 1) / step) * step
	if ymaxNice < step {
		ymaxNice = step
	}

	nDays := len(days)
	if nDays < 1 {
		nDays = 1
	}
	barW := wChart / float64(nDays)

	var bars strings.Builder
	for i, d := range days {
		if d.ContributionCount <= 0 {
			continue
		}
		bh := (float64(d.ContributionCount) / float64(ymaxNice)) * hChart
		bx := float64(i) * barW
		by := hChart - bh
		bw := math.Max(barW*0.85, 0.65)
		fmt.Fprintf(&bars, `<rect class="bar" x="%.2f" y="%.2f" width="%.2f" height="%.2f" fill="#D5C4B4"></rect>`, bx, by, bw, bh)
	}

	var monthTicks strings.Builder
	seenMonths := make(map[string]bool)
	for i, d := range days {
		if len(d.Date) < 10 {
			continue
		}
		ym := d.Date[:7]
		if !seenMonths[ym] && d.Date[8:10] <= "07" {
			seenMonths[ym] = true
			t, err := time.Parse("2006-01-02", d.Date)
			if err == nil {
				x := float64(i) * barW
				fmt.Fprintf(&monthTicks, `<g class="tick" transform="translate(%.1f,0)"><line stroke="currentColor" y2="6"></line><text fill="currentColor" y="9" dy="0.71em">%s</text></g>`, x, t.Format("Jan"))
			}
		}
	}

	var yTicks strings.Builder
	for v := 0; v <= ymaxNice; v += step {
		y := hChart - (float64(v)/float64(ymaxNice))*hChart + 0.5
		fmt.Fprintf(&yTicks, `<g class="tick" transform="translate(0,%.1f)"><line stroke="currentColor" x2="-6"></line><text fill="currentColor" x="-9" dy="0.32em">%d</text></g>`, y, v)
	}

	return `<svg xmlns="http://www.w3.org/2000/svg" width="340" height="200" viewBox="0 0 340 200">` +
		"<style>* {\n          font-family: 'Segoe UI', Ubuntu, \"Helvetica Neue\", Sans-Serif\n        }</style>" +
		`<g class="gpsc-root">` +
		`<rect x="1" y="1" rx="5" ry="5" height="99%" width="99.41176470588235%" stroke="#2C2825" stroke-width="1" fill="#141211" stroke-opacity="1"></rect>` +
		`<text x="30" y="40" class="gpsc-item" style="--gpsc-i: 0; font-size: 22px; fill: #D5C4B4;">Commits (Last 90 Days)</text>` +
		`<g transform="translate(0,40)">` +
		`<g color="#D5C4B4" transform="translate(38,20)">` +
		fmt.Sprintf(`<g color="#EBE4DC" transform="translate(0,%.0f)" fill="none" font-size="10" font-family="sans-serif" text-anchor="middle">`, hChart) +
		fmt.Sprintf(`<path class="domain" stroke="currentColor" d="M0,0.5H%.1f"></path>`, wChart) +
		monthTicks.String() +
		`</g>` +
		`<g color="#EBE4DC" transform="translate(0,0)" fill="none" font-size="10" font-family="sans-serif" text-anchor="end">` +
		fmt.Sprintf(`<path class="domain" stroke="currentColor" d="M-6,%.1fH0.5V0.5H-6"></path>`, hChart+0.5) +
		yTicks.String() +
		`</g>` +
		bars.String() +
		`<g><text y="130" x="240" style="fill: #EBE4DC; font-size: 10px;">per day</text></g>` +
		`</g></g></g></svg>`
}

var (
	starsRe   = regexp.MustCompile(`(<text x="130" y="14" class="gpsc-item" style="--gpsc-i: 0;[^"]*">)[^<]*(</text>)`)
	contribRe = regexp.MustCompile(`(<text x="130" y="114\.8" class="gpsc-item" style="--gpsc-i: 4;[^"]*">)[^<]*(</text>)`)
)

func patchStatsSVG(svgText string, totalStars, contributedTotal int) string {
	starsStr := html.EscapeString(abbreviateNumber(totalStars))
	contribStr := html.EscapeString(abbreviateNumber(contributedTotal))
	svgText = starsRe.ReplaceAllString(svgText, "${1}"+starsStr+"${2}")
	svgText = contribRe.ReplaceAllString(svgText, "${1}"+contribStr+"${2}")
	return svgText
}

func applyPalette(outputDir string) error {
	files, err := filepath.Glob(filepath.Join(outputDir, "*.svg"))
	if err != nil {
		return err
	}
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(raw)
		for _, pair := range paletteReplacements {
			text = strings.ReplaceAll(text, pair[0], pair[1])
		}
		if err := os.WriteFile(path, []byte(text), 0644); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	token := os.Getenv("GITHUB_TOKEN")
	if token == "" {
		fmt.Fprintln(os.Stderr, "GITHUB_TOKEN is required")
		os.Exit(1)
	}
	username := os.Getenv("GITHUB_USERNAME")
	if username == "" {
		username = "hanamuramiyu"
	}
	outputDir := os.Getenv("OUTPUT_DIR")
	if outputDir == "" {
		outputDir = filepath.Join("profile-summary-card-output", "github_dark")
	}

	if err := applyPalette(outputDir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	ownAndCollab, allRepos, contributedTotal, calendarDays, err := fetchAllReposAndStats(token, username)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	totalStars := 0
	for _, r := range ownAndCollab {
		totalStars += r.StargazerCount
	}

	if err := os.WriteFile(filepath.Join(outputDir, "1-repos-per-language.svg"), []byte(buildReposPerLanguageSVG(allRepos)), 0644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	allowedEmails := parseAuthorEmails(os.Getenv("COMMIT_AUTHOR_EMAILS"), username)
	colors := buildLangColors(allRepos)
	commitTotals, matchedCommits, okRepos, failRepos := collectCommitLanguages(token, username, allRepos, allowedEmails)
	commitSVG, topCommit := buildCommitsPerLanguageSVG(commitTotals, colors)
	fmt.Printf("repos=%d ok=%d fail=%d commits=%d\n", len(allRepos), okRepos, failRepos, matchedCommits)
	for _, item := range topCommit {
		fmt.Printf("commit_lang %s %d\n", item.Name, item.Value)
	}
	if err := os.WriteFile(filepath.Join(outputDir, "2-most-commit-language.svg"), []byte(commitSVG), 0644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	statsPath := filepath.Join(outputDir, "3-stats.svg")
	if raw, err := os.ReadFile(statsPath); err == nil {
		updated := patchStatsSVG(string(raw), totalStars, contributedTotal)
		if err := os.WriteFile(statsPath, []byte(updated), 0644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}

	if len(calendarDays) > 0 {
		if err := os.WriteFile(filepath.Join(outputDir, "4-productive-time.svg"), []byte(buildCommitsLast90DaysSVG(calendarDays)), 0644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}
