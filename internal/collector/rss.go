package collector

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"strings"
)

// rssItem holds the text of every element inside an <item>, keyed by
// lowercase local name (namespaces ignored), in document order.
type rssItem map[string][]string

// Get returns the first value of an element.
func (it rssItem) Get(name string) string {
	if v := it[name]; len(v) > 0 {
		return strings.TrimSpace(v[0])
	}
	return ""
}

// All returns every value of an element.
func (it rssItem) All(name string) []string {
	var out []string
	for _, v := range it[name] {
		if s := strings.TrimSpace(v); s != "" {
			out = append(out, s)
		}
	}
	return out
}

type rssFeed struct {
	Title string
	Items []rssItem
}

// parseRSS reads RSS 2.0 feeds generically so that vendor extensions
// (tt:locations, region, remoteStatus...) are available without schemas.
func parseRSS(body []byte) (*rssFeed, error) {
	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.Strict = false
	dec.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	feed := &rssFeed{}
	var (
		stack []string
		texts []*strings.Builder
		item  rssItem
	)
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if name == "item" || name == "entry" {
				item = rssItem{}
			}
			stack = append(stack, name)
			texts = append(texts, &strings.Builder{})
		case xml.CharData:
			if len(texts) > 0 {
				texts[len(texts)-1].Write(t)
			}
		case xml.EndElement:
			if len(stack) == 0 {
				continue
			}
			name, text := stack[len(stack)-1], texts[len(texts)-1].String()
			stack, texts = stack[:len(stack)-1], texts[:len(texts)-1]
			switch {
			case name == "item" || name == "entry":
				feed.Items = append(feed.Items, item)
				item = nil
			case item != nil:
				item[name] = append(item[name], text)
			case name == "title" && feed.Title == "" && len(stack) > 0 && stack[len(stack)-1] == "channel":
				feed.Title = strings.TrimSpace(text)
			}
		}
	}
	return feed, nil
}
