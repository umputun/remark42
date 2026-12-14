package chroma

import (
	"fmt"
	"iter"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dlclark/regexp2/v2"
)

// A Rule is the fundamental matching unit of the Regex lexer state machine.
type Rule struct {
	Pattern string
	Type    Emitter
	Mutator Mutator
}

// Words creates a regex that matches any of the given literal words.
//
// The words are captured as a group between prefix and suffix. Where several
// words match, the longest is preferred.
func Words(prefix, suffix string, words ...string) string {
	return prefix + `(` + wordAlternation(words) + `)` + suffix
}

// wordAlternation factors words by common prefix so a non-matching input fails
// after its first few characters instead of being compared against every word.
func wordAlternation(words []string) string {
	terminal := false
	children := map[rune][]string{}
	for _, word := range words {
		if word == "" {
			terminal = true
			continue
		}
		r, size := utf8.DecodeRuneInString(word)
		children[r] = append(children[r], word[size:])
	}
	alternatives := make([]string, 0, len(children))
	for _, r := range slices.Sorted(maps.Keys(children)) {
		alternatives = append(alternatives, regexp.QuoteMeta(string(r))+wordAlternation(children[r]))
	}
	switch {
	case len(alternatives) == 0:
		return ""
	case len(alternatives) == 1 && !terminal:
		return alternatives[0]
	}
	group := "(?:" + strings.Join(alternatives, "|") + ")"
	if terminal {
		group += "?"
	}
	return group
}

// Rules maps from state to a sequence of Rules.
type Rules map[string][]Rule

// Clone returns a clone of the Rules.
func (r Rules) Clone() Rules {
	out := map[string][]Rule{}
	for key, rules := range r {
		out[key] = make([]Rule, len(rules))
		copy(out[key], rules)
	}
	return out
}

// MustNewLexer creates a new Lexer with deferred rules generation or panics.
func MustNewLexer(config *Config, rules func() Rules) *RegexLexer {
	lexer, err := NewLexer(config, rules)
	if err != nil {
		panic(err)
	}
	return lexer
}

// NewLexer creates a new regex-based Lexer.
//
// "rules" is a state machine transition map. Each key is a state. Values are sets of rules
// that match input, optionally modify lexer state, and output tokens.
func NewLexer(config *Config, rulesFunc func() Rules) (*RegexLexer, error) {
	if config == nil {
		config = &Config{}
	}
	if err := config.validateGlobs(); err != nil {
		return nil, err
	}
	r := &RegexLexer{
		config:         config,
		fetchRulesFunc: func() (Rules, ruleWords, error) { return rulesFunc(), nil, nil },
	}
	return r, nil
}

// A CompiledRule is a Rule with a pre-compiled regex.
//
// Note that regular expressions are lazily compiled on first use of the lexer.
type CompiledRule struct {
	Rule
	Regexp *regexp2.Regexp
	flags  string
	// words, if set, matches this rule instead of Regexp.
	words *wordMatcher
}

// CompiledRules is a map of rule name to sequence of compiled rules in that rule.
type CompiledRules map[string][]*CompiledRule

// ruleWords holds each XML rule's word list, aligned by index with its state's rules.
type ruleWords map[string][]*wordList

// LexerState contains the state for a single lex.
type LexerState struct {
	Lexer    *RegexLexer
	Registry *LexerRegistry
	Text     []rune
	Pos      int
	Rules    CompiledRules
	Stack    []string
	State    string
	Rule     int
	// Group matches.
	Groups []string
	// Named Group matches.
	NamedGroups    map[string]string
	mutatorContext map[any]any
	options        *TokeniseOptions
	newlineAdded   bool
}

// Set a value in the context shared by Mutators and Emitters during one
// tokenisation.
func (l *LexerState) Set(key any, value any) {
	l.mutatorContext[key] = value
}

// Get a value set by Set.
func (l *LexerState) Get(key any) any {
	return l.mutatorContext[key]
}

// Nested returns the option for an Emitter to tokenise part of the current
// match with another Lexer, or this one, starting in state.
func (l *LexerState) Nested(state string) TokeniseOption {
	return func(o *TokeniseOptions) {
		o.State = state
		o.Nested = true
		o.Trace = l.options.Trace
		// The text was already normalised, or not, by the outermost call.
		o.EnsureLF = false
	}
}

func yieldTokens(seq iter.Seq[Token], yield func(Token) bool) bool {
	for t := range seq {
		if t.Type == Ignore {
			continue
		}
		if !yield(t) {
			return false
		}
	}
	return true
}

// Iterator returns an iterator over tokens from the lexer.
func (l *LexerState) Iterator() iter.Seq[Token] { // nolint: gocognit
	return func(yield func(Token) bool) {
		trace := l.options.Trace
		end := len(l.Text)
		if l.newlineAdded {
			end--
		}
		// Zero-width push/pop can oscillate forever without advancing Pos.
		// Count consecutive iterations at the same position instead of hashing
		// the stack on every match (map + strings.Join).
		const maxStuckIters = 1000
		stuck := 0
		lastPos := -1
		for l.Pos < end && len(l.Stack) > 0 {
			if l.Pos != lastPos {
				lastPos = l.Pos
				stuck = 0
			} else {
				stuck++
				if stuck >= maxStuckIters {
					l.Pos++
					if !yield(Token{Error, string(l.Text[l.Pos-1 : l.Pos])}) {
						return
					}
					stuck = 0
					continue
				}
			}

			l.State = l.Stack[len(l.Stack)-1]
			selectedRule, ok := l.Rules[l.State]
			if !ok {
				panic("unknown state " + l.State)
			}
			var start time.Time
			if trace != nil {
				start = time.Now()
			}
			ruleIndex, rule, groups, namedGroups, err := matchRules(l.Text, l.Pos, selectedRule)
			if err != nil {
				// The iterator cannot return an error, so panic and let the Formatter recover it.
				panic(fmt.Errorf("%s: state %s: %w", l.Lexer.config.Name, l.State, err))
			}
			if trace != nil {
				length := -1
				if groups != nil {
					length = len(groups[0])
				}
				trace(Trace{
					Lexer:   l.Lexer.config.Name,
					State:   l.State,
					Rule:    ruleIndex,
					Pattern: rule.Pattern,
					Pos:     l.Pos,
					Length:  length,
					Elapsed: float64(time.Since(start)) / float64(time.Millisecond),
				})
			}
			// No match.
			if groups == nil {
				// From Pygments :\
				//
				// If the RegexLexer encounters a newline that is flagged as an error token, the stack is
				// emptied and the lexer continues scanning in the 'root' state. This can help producing
				// error-tolerant highlighting for erroneous input, e.g. when a single-line string is not
				// closed.
				if l.Text[l.Pos] == '\n' && l.State != l.options.State {
					l.Stack = []string{l.options.State}
					continue
				}
				l.Pos++
				if !yield(Token{Error, string(l.Text[l.Pos-1 : l.Pos])}) {
					return
				}
				continue
			}
			l.Rule = ruleIndex
			l.Groups = groups
			l.NamedGroups = namedGroups
			l.Pos += utf8.RuneCountInString(groups[0])
			progressed := groups[0] != ""
			if rule.Mutator != nil {
				depth, top := len(l.Stack), l.State
				if err := rule.Mutator.Mutate(l); err != nil {
					panic(err)
				}
				progressed = progressed || len(l.Stack) != depth || len(l.Stack) == 0 || l.Stack[len(l.Stack)-1] != top
			}
			var seq iter.Seq[Token]
			if rule.Type != nil {
				seq = rule.Type.Emit(l.Groups, l)
			}
			if !progressed {
				// A zero-width match that did not change state will never advance.
				l.Pos++
				if !yield(Token{Error, string(l.Text[l.Pos-1 : l.Pos])}) {
					return
				}
			}
			if seq != nil && !yieldTokens(seq, yield) {
				return
			}
		}

		// If we get to here and we still have text, return it as an error.
		if l.Pos < end && len(l.Stack) == 0 {
			value := string(l.Text[l.Pos:end])
			l.Pos = end
			yield(Token{Type: Error, Value: value})
		}
	}
}

// MatchTimeout bounds each attempt to match a rule.
//
// It is read when a lexer is first used, so set it before then.
var MatchTimeout = 2 * time.Second

// RegexLexer is the default lexer implementation used in Chroma.
type RegexLexer struct {
	registry *LexerRegistry // The LexerRegistry this Lexer is associated with, if any.
	config   *Config
	analyser func(text string) float32

	mu             sync.Mutex
	compiled       bool
	rawRules       Rules
	rawWords       ruleWords
	rules          map[string][]*CompiledRule
	fetchRulesFunc func() (Rules, ruleWords, error)
	compileOnce    sync.Once
	compileError   error
}

func (r *RegexLexer) String() string {
	return r.config.Name
}

// Rules in the Lexer.
func (r *RegexLexer) Rules() (Rules, error) {
	if err := r.needRules(); err != nil {
		return nil, err
	}
	return r.rawRules, nil
}

// SetRegistry the lexer will use to lookup other lexers if necessary.
func (r *RegexLexer) SetRegistry(registry *LexerRegistry) Lexer {
	r.registry = registry
	return r
}

// SetAnalyser sets the analyser function used to perform content inspection.
func (r *RegexLexer) SetAnalyser(analyser func(text string) float32) Lexer {
	r.analyser = analyser
	return r
}

// AnalyseText scores how likely a fragment of text is to match this lexer, between 0.0 and 1.0.
func (r *RegexLexer) AnalyseText(text string) float32 {
	if r.analyser != nil {
		return r.analyser(text)
	}
	return 0
}

// Config returns the Config for this Lexer.
func (r *RegexLexer) Config() *Config {
	return r.config
}

// Regex compilation is deferred until the lexer is used. This is to avoid significant init() time costs.
func (r *RegexLexer) maybeCompile() (err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.compiled {
		return nil
	}
	for state, rules := range r.rules {
		for i, rule := range rules {
			if rule.Regexp == nil {
				pattern := "(?:" + rule.Pattern + ")"
				if rule.flags != "" {
					pattern = "(?" + rule.flags + ")" + pattern
				}
				pattern = `\G` + pattern
				// Long tokens such as big comments exceed regexp2's default stack limit; MatchTimeout bounds runaway matches.
				rule.Regexp, err = regexp2.Compile(pattern, regexp2.OptionMaxBacktrackingStackSize(-1))
				if err != nil {
					return fmt.Errorf("failed to compile rule %s.%d: %s", state, i, err)
				}
				rule.Regexp.MatchTimeout = MatchTimeout
			}
		}
	}
	// Mutators can't be tracked individually as include splicing duplicates rules.
	const mutatorLimit = 10000
	restarts := 0
restart:
	if restarts++; restarts > mutatorLimit {
		return fmt.Errorf("lexer mutators did not converge after %d iterations; a LexerMutator may have failed to remove itself", mutatorLimit)
	}
	for state := range r.rules {
		for i := range len(r.rules[state]) {
			rule := r.rules[state][i]
			if compile, ok := rule.Mutator.(LexerMutator); ok {
				if err := compile.MutateLexer(r.rules, state, i); err != nil {
					return err
				}
				// Process the rules again in case the mutator added/removed rules.
				//
				// This sounds bad, but shouldn't be significant in practice.
				goto restart
			}
		}
	}
	// Validate emitters and mutators
	for state := range r.rules {
		for i := range len(r.rules[state]) {
			rule := r.rules[state][i]
			if validate, ok := rule.Type.(ValidatingEmitter); ok {
				if err := validate.ValidateEmitter(rule); err != nil {
					return fmt.Errorf("%s: %s: %s: %w", r.config.Name, state, rule.Pattern, err)
				}
			}
			if validate, ok := rule.Mutator.(ValidatingMutator); ok {
				if err := validate.ValidateMutator(r.rules); err != nil {
					return fmt.Errorf("%s: %s: %s: %w", r.config.Name, state, rule.Pattern, err)
				}
			}
		}
	}
	r.compiled = true
	return nil
}

func (r *RegexLexer) fetchRules() error {
	rules, words, err := r.fetchRulesFunc()
	if err != nil {
		return fmt.Errorf("%s: failed to compile rules: %w", r.config.Name, err)
	}
	if _, ok := rules["root"]; !ok {
		return fmt.Errorf("no \"root\" state")
	}
	flags := ""
	if !r.config.NotMultiline {
		flags += "m"
	}
	if r.config.CaseInsensitive {
		flags += "i"
	}
	if r.config.DotAll {
		flags += "s"
	}
	compiledRules := map[string][]*CompiledRule{}
	for state, rules := range rules {
		compiledRules[state] = nil
		for i, rule := range rules {
			compiled := &CompiledRule{Rule: rule, flags: flags}
			if i < len(words[state]) && words[state][i] != nil {
				compiled.words, err = newWordMatcher(words[state][i], flags, r.config.CaseInsensitive)
				if err != nil {
					return fmt.Errorf("%s: %s: %w", r.config.Name, state, err)
				}
			}
			compiledRules[state] = append(compiledRules[state], compiled)
		}
	}

	r.rawRules = rules
	r.rawWords = words
	r.rules = compiledRules
	return nil
}

func (r *RegexLexer) needRules() error {
	if err := r.fetchRulesOnce(); err != nil {
		return err
	}
	return r.maybeCompile()
}

func (r *RegexLexer) fetchRulesOnce() error {
	if r.fetchRulesFunc != nil {
		r.compileOnce.Do(func() {
			r.compileError = r.fetchRules()
		})
	}
	return r.compileError
}

// Tokenise text using lexer, returning an iterator.
func (r *RegexLexer) Tokenise(text string, opts ...TokeniseOption) (iter.Seq[Token], error) {
	err := r.needRules()
	if err != nil {
		return nil, err
	}
	options := NewTokeniseOptions(opts...)
	if options.EnsureLF {
		text = ensureLF(text)
	}
	newlineAdded := false
	if !options.Nested && r.config.EnsureNL && !strings.HasSuffix(text, "\n") {
		text += "\n"
		newlineAdded = true
	}
	state := &LexerState{
		Registry:       r.registry,
		newlineAdded:   newlineAdded,
		options:        &options,
		Lexer:          r,
		Text:           []rune(text),
		Stack:          []string{options.State},
		Rules:          r.rules,
		mutatorContext: map[any]any{},
	}
	return state.Iterator(), nil
}

func matchRules(text []rune, pos int, rules []*CompiledRule) (int, *CompiledRule, []string, map[string]string, error) {
	for i, rule := range rules {
		if rule.words != nil {
			end, err := rule.words.match(text, pos)
			if err != nil {
				return 0, nil, nil, nil, fmt.Errorf("matching %q: %w", rule.Pattern, err)
			}
			if end < 0 {
				continue
			}
			word := string(text[pos:end])
			return i, rule, []string{word, word}, map[string]string{"0": word, "1": word}, nil
		}
		match, err := rule.Regexp.FindRunesMatchStartingAt(text, pos)
		if err != nil {
			return 0, nil, nil, nil, fmt.Errorf("matching %q: %w", rule.Pattern, err)
		}
		if match != nil && match.RuneIndex == pos {
			matchGroups := match.Groups()
			groups := make([]string, len(matchGroups))
			namedGroups := make(map[string]string, len(matchGroups))
			for i, g := range matchGroups {
				groups[i] = g.String()
				namedGroups[g.Name] = groups[i]
			}
			return i, rule, groups, namedGroups, nil
		}
	}
	return 0, &CompiledRule{}, nil, nil, nil
}

// replace \r and \r\n with \n
// same as strings.ReplaceAll but more efficient
func ensureLF(text string) string {
	buf := make([]byte, len(text))
	var j int
	for i := range len(text) {
		c := text[i]
		if c == '\r' {
			if i < len(text)-1 && text[i+1] == '\n' {
				continue
			}
			c = '\n'
		}
		buf[j] = c
		j++
	}
	return string(buf[:j])
}
