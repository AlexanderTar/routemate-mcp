package ref

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// Free text without a postcode, such as a calendar venue, often holds more
// than the place: a business inside it ('Gymboree O2 Centre') or the city
// after it. When the whole text finds nothing, shorter runs of its words are
// tried. The planner is fuzzy enough to name an unrelated place for a stray
// word ('Gymboree' gives Jamboree), so a shorter phrase only resolves on an
// exact name; anything less is offered back as a suggestion.

const (
	// maxPartWords is the longest shorter phrase tried. With the two-word
	// minimum it bounds the lookups one unknown input costs.
	maxPartWords = 4
	// maxSuggestions is how many names an ambiguous input is offered.
	maxSuggestions = 3
)

// cityRe is a trailing city or country, which narrows nothing here.
var cityRe = regexp.MustCompile(`(?i)(\s*,\s*(greater london|london|england|united kingdom|uk))+[\s.]*$`)

// houseNumberRe is a word that numbers a building: '12', '221B'.
var houseNumberRe = regexp.MustCompile(`^\d+[A-Za-z]?\W*$`)

// commonWords, like street words, are shared by too many names to tell one
// place from another on their own.
var commonWords = map[string]bool{
	"centre": true, "center": true, "london": true, "park": true,
	"school": true, "station": true, "underground": true, "rail": true,
	"tube": true, "the": true,
}

// generic reports whether a word says nothing about which place is meant.
func generic(word string) bool { return commonWords[word] || streetWords[word] }

// match is a place a lookup offered, with its name less the area label.
type match struct {
	name string
	res  Resolution
}

func plannerMatches(opts []Candidate) []match {
	out := make([]match, 0, len(opts))
	for _, opt := range opts {
		out = append(out, match{name: nameAfterArea(opt.Name), res: candidatePlace(opt)})
	}
	return out
}

// unresolvedError is a place that could not be pinned down. suggestions are
// the names to ask about; candidates are the places whose names hold part of
// the input, which Find lists.
type unresolvedError struct {
	input       string
	suggestions []string
	candidates  []Resolution
}

func (e *unresolvedError) Error() string {
	var ask string
	switch names := e.suggestions; len(names) {
	case 0:
		return fmt.Sprintf("ref: could not resolve %q: give %s", e.input, whatToGive)
	case 1:
		ask = names[0]
	case 2:
		ask = names[0] + " or " + names[1]
	default:
		ask = strings.Join(names[:len(names)-1], ", ") + ", or " + names[len(names)-1]
	}
	return fmt.Sprintf("ref: could not resolve %q: did you mean %s? Give that name, %s", e.input, ask, whatToGive)
}

// resolveName resolves free text without a postcode: the whole text, then
// without a trailing city, then shorter runs of its words.
func (r *Resolver) resolveName(ctx context.Context, query string) (Resolution, error) {
	resolved, offered, err := r.lookupName(ctx, query)
	if err == nil {
		return resolved, nil
	}
	core := cityRe.ReplaceAllString(query, "")
	if core != query && !errors.Is(err, tfl.ErrUnavailable) {
		var more []match
		if resolved, more, err = r.lookupName(ctx, core); err == nil {
			return resolved, nil
		}
		offered = append(offered, more...)
	}
	if errors.Is(err, tfl.ErrUnavailable) {
		return Resolution{}, failed(query, err)
	}
	return r.resolvePart(ctx, query, core, offered)
}

// lookupName resolves one phrase: station names to the top search match,
// anything else (addresses, points of interest) through the planner's
// disambiguation. A phrase that does not resolve gives the candidates the
// planner offered, and an error holding both lookups' causes.
func (r *Resolver) lookupName(ctx context.Context, query string) (Resolution, []match, error) {
	places, resp, searchErr := r.search(ctx, query)
	if searchErr == nil {
		return Resolution{Place: places[0]}.from(resp), nil, nil
	}
	found, opts, planErr := r.locate(ctx, query, "address")
	if planErr == nil && opts != nil {
		found, planErr = PickDisambiguation(query, opts)
	}
	if planErr == nil {
		return found, nil, nil
	}
	return Resolution{}, plannerMatches(opts), errors.Join(searchErr, planErr)
}

// resolvePart tries shorter runs of the words in core, longest first, the end
// of the text before its start: a venue usually follows the business in it.
// offered are the candidates already seen, for a suggestion if none resolves.
func (r *Resolver) resolvePart(ctx context.Context, query, core string, offered []match) (Resolution, error) {
	words := strings.Fields(core)
	var near []match
	for n := min(len(words)-1, maxPartWords); n >= 2; n-- {
		for _, at := range []int{len(words) - n, 0} {
			part := strings.Trim(strings.Join(words[at:at+n], " "), ",;.")
			// 'Road Underground Station' names no particular place.
			if !slices.ContainsFunc(wordsOf(part), func(w string) bool { return !generic(w) }) {
				continue
			}
			matches, exact, err := r.lookupPart(ctx, part)
			if err != nil {
				return Resolution{}, failed(query, err)
			}
			offered = append(offered, matches...)
			dropped := slices.Concat(words[:at], words[at+n:])
			if len(exact) > 0 && samePlace(exact) && namesVenue(part, dropped) {
				resolved := exact[0].res
				resolved.Assumed = true
				resolved.Note = fmt.Sprintf("assuming %q for %q", exact[0].name, query)
				return resolved, nil
			}
			if near != nil {
				continue
			}
			if len(exact) > 0 {
				near = exact
				continue
			}
			lower := strings.ToLower(part)
			for _, m := range matches {
				if strings.Contains(strings.ToLower(m.name), lower) {
					near = append(near, m)
				}
			}
		}
	}
	miss := &unresolvedError{input: query}
	for _, m := range near {
		candidate := m.res
		candidate.Assumed = true
		candidate.Note = fmt.Sprintf("possible match for %q", query)
		miss.candidates = append(miss.candidates, candidate)
		if len(miss.suggestions) < maxSuggestions && !slices.Contains(miss.suggestions, m.name) {
			miss.suggestions = append(miss.suggestions, m.name)
		}
	}
	if len(near) == 0 {
		if name := closest(query, offered); name != "" {
			miss.suggestions = []string{name}
		}
	}
	return Resolution{}, miss
}

// lookupPart returns what a shorter phrase matches, and which of those carry
// exactly that name: stop search first, then the planner. The only error is
// the backend giving no answer.
func (r *Resolver) lookupPart(ctx context.Context, part string) (matches, exact []match, err error) {
	named := func() []match {
		return slices.DeleteFunc(slices.Clone(matches), func(m match) bool { return !isExactName(part, m.name) })
	}
	places, resp, searchErr := r.search(ctx, part)
	if errors.Is(searchErr, tfl.ErrUnavailable) {
		return nil, nil, searchErr
	}
	for _, place := range places {
		matches = append(matches, match{name: place.Name, res: Resolution{Place: place}.from(resp)})
	}
	if exact = named(); len(exact) > 0 {
		return matches, exact, nil
	}
	found, opts, planErr := r.locate(ctx, part, "address")
	if errors.Is(planErr, tfl.ErrUnavailable) {
		return nil, nil, planErr
	}
	slices.SortStableFunc(opts, func(a, b Candidate) int {
		switch {
		case preferred(part, a, b):
			return -1
		case preferred(part, b, a):
			return 1
		}
		return 0
	})
	matches = append(matches, plannerMatches(opts)...)
	if planErr == nil && opts == nil {
		matches = append(matches, match{name: nameAfterArea(found.Place.Name), res: found})
	}
	return matches, named(), nil
}

// samePlace reports whether every match lies close to the first, so that
// same-named entries are one place (a venue and the stop outside it).
func samePlace(matches []match) bool {
	first := matches[0].res.Place
	return !slices.ContainsFunc(matches, func(m match) bool {
		return distanceM(first.Lat, first.Lon, m.res.Place.Lat, m.res.Place.Lon) > postcodeMaxDriftM
	})
}

// namesVenue reports whether part can stand for the whole input: it is not
// just a street, and no house number was dropped to get it. Either would plan
// to a different address from the one given.
func namesVenue(part string, dropped []string) bool {
	words := wordsOf(part)
	return !streetWords[words[len(words)-1]] && !slices.ContainsFunc(dropped, houseNumberRe.MatchString)
}

// closest is the offered name sharing the most words with the query, among
// those sharing at least one telling word; the first of equals wins.
func closest(query string, offered []match) string {
	asked := wordsOf(query)
	telling := slices.DeleteFunc(distinctiveTokens(query), generic)
	best, bestShared := "", 0
	for _, m := range offered {
		words := wordsOf(m.name)
		has := func(w string) bool { return slices.Contains(words, w) }
		if !slices.ContainsFunc(telling, has) {
			continue
		}
		shared := 0
		for _, w := range asked {
			if has(w) {
				shared++
			}
		}
		if shared > bestShared {
			best, bestShared = m.name, shared
		}
	}
	return best
}

// wordsOf splits s into lower-case words.
func wordsOf(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}
