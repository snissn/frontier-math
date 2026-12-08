//go:build !(js && wasm)

package searchdb

import (
	"encoding/json"
	"sort"
	"strings"
)

var ignoredAuthorNorms = map[string]bool{
	"":                   true,
	"et al":              true,
	"et al.":             true,
	"unknown":            true,
	"anonymous":          true,
	"various":            true,
	"wikipedia":          true,
	"mathlib":            true,
	"stacks project":     true,
	"the stacks project": true,
}

var canonicalOrgAuthor = map[string]string{
	"google deepmind":               "Google DeepMind",
	"deepmind":                      "Google DeepMind",
	"google deepmind formalization": "Google DeepMind",
	"openai":                        "OpenAI",
	"anthropic":                     "Anthropic",
	"claude":                        "Anthropic",
	"axiom":                         "Axiom",
	"axiom math":                    "Axiom",
	"axiommath":                     "Axiom",
}

func isFullHumanAuthorName(name string) bool {
	if len(strings.Fields(name)) >= 2 {
		return true
	}
	dot := strings.IndexByte(name, '.')
	return dot > 0 && dot < len(name)-1
}

// splitAuthorNames splits a paper's author string into individual clean author names.
func splitAuthorNames(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	// Replace " and " / " & " / ";" with commas before splitting.
	s := strings.ReplaceAll(raw, ";", ",")
	s = strings.ReplaceAll(s, " and ", ", ")
	s = strings.ReplaceAll(s, " & ", ", ")
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		name := strings.TrimSpace(p)
		name = strings.Trim(name, `"'()[]`)
		name = strings.TrimSuffix(name, " et al.")
		name = strings.TrimSuffix(name, " et al")
		name = strings.TrimSpace(name)
		if len(name) < 3 || len(name) > 80 {
			continue
		}
		norm := normalizeAuthorName(name)
		if ignoredAuthorNorms[norm] || len(norm) < 3 {
			continue
		}
		// Skip entries that look like pure years or URLs.
		if strings.HasPrefix(norm, "http") || strings.HasPrefix(norm, "arxiv") {
			continue
		}
		if orgDisplay, isOrg := canonicalOrgAuthor[norm]; isOrg {
			name = orgDisplay
			norm = normalizeAuthorName(orgDisplay)
		} else if !isFullHumanAuthorName(name) {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, name)
	}
	return out
}

func normalizeAuthorName(name string) string {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(name)))
	return strings.Join(fields, " ")
}

type authorAccum struct {
	name        string
	norm        string
	papers      []PaperSummary
	paperSeen   map[string]struct{}
	coauthors   map[string]int // coauthor norm -> shared paper count
	areaCounts  map[string]int
	totalDecls  int
	corrections int
	yearMin     int
	yearMax     int
}

const (
	maxAuthorsInDirectory = 3000
	maxCoauthorsPerAuthor = 24
	maxPapersPerAuthor    = 80
)

func buildAuthorsIndex(papers map[string]*paperAccum) ([]AuthorSummary, map[string]AuthorDetail) {
	byNorm := make(map[string]*authorAccum, len(papers)*2)
	for _, pa := range papers {
		if pa == nil || pa.authors == "" {
			continue
		}
		names := splitAuthorNames(pa.authors)
		if len(names) == 0 {
			continue
		}
		ps := pa.summary("", -1, -1)
		norms := make([]string, 0, len(names))
		for _, name := range names {
			norm := normalizeAuthorName(name)
			norms = append(norms, norm)
			acc := byNorm[norm]
			if acc == nil {
				acc = &authorAccum{
					name:       name,
					norm:       norm,
					paperSeen:  make(map[string]struct{}, 4),
					coauthors:  make(map[string]int, 8),
					areaCounts: make(map[string]int, 4),
				}
				byNorm[norm] = acc
			} else if len(name) > len(acc.name) {
				// Prefer fuller display form (e.g. "Stephen Lester" over "S. Lester").
				acc.name = name
			}
			if _, ok := acc.paperSeen[pa.id]; !ok {
				acc.paperSeen[pa.id] = struct{}{}
				acc.papers = append(acc.papers, ps)
				acc.totalDecls += pa.totalDecls
				if pa.hasCorrection {
					acc.corrections++
				}
				if ps.Area != "" {
					acc.areaCounts[ps.Area]++
				}
				if pa.year > 0 {
					if acc.yearMin == 0 || pa.year < acc.yearMin {
						acc.yearMin = pa.year
					}
					if pa.year > acc.yearMax {
						acc.yearMax = pa.year
					}
				}
			}
		}
		// Record weighted collaboration graph edges between all co-authors on this paper.
		if len(norms) > 1 && len(norms) <= 30 {
			for i := 0; i < len(norms); i++ {
				ai := byNorm[norms[i]]
				for j := i + 1; j < len(norms); j++ {
					aj := byNorm[norms[j]]
					ai.coauthors[norms[j]]++
					aj.coauthors[norms[i]]++
				}
			}
		}
	}

	all := make([]*authorAccum, 0, len(byNorm))
	for _, acc := range byNorm {
		all = append(all, acc)
	}
	sort.Slice(all, func(i, j int) bool {
		if len(all[i].papers) != len(all[j].papers) {
			return len(all[i].papers) > len(all[j].papers)
		}
		if all[i].totalDecls != all[j].totalDecls {
			return all[i].totalDecls > all[j].totalDecls
		}
		return all[i].name < all[j].name
	})

	limit := len(all)
	if limit > maxAuthorsInDirectory {
		limit = maxAuthorsInDirectory
	}

	directory := make([]AuthorSummary, 0, limit)
	details := make(map[string]AuthorDetail, limit)

	for _, acc := range all[:limit] {
		areas := make([]FacetCount, 0, len(acc.areaCounts))
		for a, c := range acc.areaCounts {
			areas = append(areas, FacetCount{Name: a, Count: c})
		}
		sort.Slice(areas, func(i, j int) bool {
			if areas[i].Count != areas[j].Count {
				return areas[i].Count > areas[j].Count
			}
			return areas[i].Name < areas[j].Name
		})
		topAreas := make([]string, 0, min(3, len(areas)))
		for i := 0; i < len(areas) && i < 3; i++ {
			topAreas = append(topAreas, areas[i].Name)
		}

		coList := make([]AuthorCoauthor, 0, len(acc.coauthors))
		for coNorm, shared := range acc.coauthors {
			coAcc := byNorm[coNorm]
			coName := coNorm
			if coAcc != nil {
				coName = coAcc.name
			}
			coList = append(coList, AuthorCoauthor{
				Name:         coName,
				Norm:         coNorm,
				SharedPapers: shared,
			})
		}
		sort.Slice(coList, func(i, j int) bool {
			if coList[i].SharedPapers != coList[j].SharedPapers {
				return coList[i].SharedPapers > coList[j].SharedPapers
			}
			return coList[i].Name < coList[j].Name
		})
		if len(coList) > maxCoauthorsPerAuthor {
			coList = coList[:maxCoauthorsPerAuthor]
		}

		sort.Slice(acc.papers, func(i, j int) bool {
			if acc.papers[i].Year != acc.papers[j].Year {
				return acc.papers[i].Year > acc.papers[j].Year
			}
			if acc.papers[i].Decls != acc.papers[j].Decls {
				return acc.papers[i].Decls > acc.papers[j].Decls
			}
			return acc.papers[i].Title < acc.papers[j].Title
		})
		paperSlice := acc.papers
		if len(paperSlice) > maxPapersPerAuthor {
			paperSlice = paperSlice[:maxPapersPerAuthor]
		}

		directory = append(directory, AuthorSummary{
			Name:           acc.name,
			Norm:           acc.norm,
			Papers:         len(acc.papers),
			Decls:          acc.totalDecls,
			CoauthorsCount: len(acc.coauthors),
			Corrections:    acc.corrections,
			TopAreas:       topAreas,
			YearMin:        acc.yearMin,
			YearMax:        acc.yearMax,
		})
		details[acc.norm] = AuthorDetail{
			Name:        acc.name,
			Norm:        acc.norm,
			Papers:      paperSlice,
			Coauthors:   coList,
			Areas:       areas,
			TotalDecls:  acc.totalDecls,
			Corrections: acc.corrections,
		}
	}
	return directory, details
}

func marshalAuthorSummaryList(dir []AuthorSummary) ([]byte, error) {
	return json.Marshal(dir)
}
