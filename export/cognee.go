// Cognee API target.
//
// Docs (checked 2026-12-07):
//   - Add:     https://docs.cognee.ai/api-reference/add/add-low-level:-ingest-files-text-or-urls-into-a-dataset-without-building-the-graph.md
//     POST /api/v1/add, multipart/form-data: data (files), datasetName
//     -> PipelineRunInfo {status, pipeline_run_id, dataset_id, dataset_name,
//     data_ids}
//   - Cognify: https://docs.cognee.ai/api-reference/cognify/cognify-low-level:-build-the-knowledge-graph-from-already-added-data.md
//     POST /api/v1/cognify {datasets: [name], runInBackground}
//   - Delete:  https://docs.cognee.ai/api-reference/datasets/delete-data.md
//     DELETE /api/v1/datasets/{dataset_id}/data/{data_id}
//   - Servers: Cognee Cloud https://{tenant}.aws.cognee.ai, self-hosted
//     http://localhost:8000. Auth: X-Api-Key header, or HTTP bearer (JWT).
//
// Uncertain, so configurable through Options.Target:
//   - auth: "api_key" (default, X-Api-Key) or "bearer" (Authorization:
//     Bearer, for self-hosted logins).
//   - tenant: Cognee Cloud tenant when Options.Endpoint is empty; without
//     both the export uses http://localhost:8000.
//   - The cognify prose uses run_in_background, the OpenAPI schema
//     runInBackground; the export sends the schema name.
//
// No update exists, so a changed document is added again and the old one
// deleted. The remote id is "<dataset_id>/<data_id>".
package export

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"

	"github.com/doluz/meeting-codec/format"
)

const (
	cogneeDefaultBase    = "http://localhost:8000"
	cogneeDefaultDataset = "meeting-codec"
)

type cogneeTarget struct{}

func (cogneeTarget) Name() string { return "cognee" }

type cogneeDoc struct {
	key      string
	filename string
	content  string
}

type citation struct{ span, hash string }

// cogneeFront renders the front block that lists a document's spans and
// hashes.
func cogneeFront(m *Meeting, doc string, items []citation) string {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("source: meeting-codec\n")
	fmt.Fprintf(&b, "document: %s\n", doc)
	fmt.Fprintf(&b, "meeting: %s\n", yamlStr(m.Meta.ID))
	fmt.Fprintf(&b, "title: %s\n", yamlStr(m.Meta.Title))
	fmt.Fprintf(&b, "date: %s\n", yamlStr(m.Meta.Date))
	fmt.Fprintf(&b, "rev: %d\n", m.Meta.Rev)
	b.WriteString("items:\n")
	for _, c := range items {
		fmt.Fprintf(&b, "  - span: %s\n    hash: %s\n", yamlStr(c.span), yamlStr(c.hash))
	}
	b.WriteString("---\n\n")
	return b.String()
}

// cogneeDocs makes up to three documents per meeting: outline, digest and
// compact transcript.
func cogneeDocs(in *Input) []cogneeDoc {
	ppl := newPeopleIndex(in)
	ms := orderedMeetings(in)
	deltas := map[*Meeting][]deltaItem{}
	for _, d := range deltaItems(ms) {
		deltas[d.Meeting] = append(deltas[d.Meeting], d)
	}
	var out []cogneeDoc
	for _, m := range ms {
		title := m.Meta.Title
		if title == "" {
			title = m.Meta.ID
		}
		base := fileName(m.Meta.ID)
		if len(m.Outline) > 0 {
			var cites []citation
			var body strings.Builder
			fmt.Fprintf(&body, "# Outline: %s (%s)\n\n", oneLine(title), m.Meta.Date)
			names := speakerNames(m, ppl)
			for _, o := range m.Outline {
				h := outlineHash(o)
				cites = append(cites, citation{o.Span.String(), h})
				var who []string
				for _, s := range o.Speakers {
					if n := names[s]; n != "" {
						who = append(who, n)
					} else {
						who = append(who, s)
					}
				}
				fmt.Fprintf(&body, "- %s %s", cite(o.Span.String(), h), oneLine(o.Topic))
				if len(who) > 0 {
					fmt.Fprintf(&body, " (speakers: %s)", strings.Join(who, ", "))
				}
				if len(o.Keywords) > 0 {
					fmt.Fprintf(&body, " (keywords: %s)", strings.Join(o.Keywords, ", "))
				}
				body.WriteString("\n")
			}
			out = append(out, cogneeDoc{key: "doc:" + m.Meta.ID + ":outline", filename: base + ".outline.md", content: cogneeFront(m, "outline", cites) + body.String()})
		}
		if ds := deltas[m]; len(ds) > 0 {
			var cites []citation
			var body strings.Builder
			fmt.Fprintf(&body, "# Digest: %s (%s)\n\n", oneLine(title), m.Meta.Date)
			for _, d := range ds {
				cites = append(cites, citation{d.Span, d.Hash})
				fmt.Fprintf(&body, "- %s %s\n", cite(d.Span, d.Hash), deltaLine(d, ppl))
			}
			out = append(out, cogneeDoc{key: "doc:" + m.Meta.ID + ":digest", filename: base + ".digest.md", content: cogneeFront(m, "digest", cites) + body.String()})
		}
		if strings.TrimSpace(m.Transcript) != "" {
			sp := meetingSpan(m).String()
			h := format.HashText(m.Transcript)
			content := cogneeFront(m, "transcript", []citation{{sp, h}}) + m.Transcript
			if !strings.HasSuffix(content, "\n") {
				content += "\n"
			}
			out = append(out, cogneeDoc{key: "doc:" + m.Meta.ID + ":transcript", filename: base + ".transcript.md", content: content})
		}
	}
	return out
}

func (t cogneeTarget) Export(ctx context.Context, in *Input, opt Options) (*Report, error) {
	if err := validateInput("cognee", in); err != nil {
		return nil, err
	}
	dataset := targetOpt(opt, "dataset", cogneeDefaultDataset)
	base := cogneeDefaultBase
	if tenant := targetOpt(opt, "tenant", ""); tenant != "" {
		base = "https://" + url.PathEscape(tenant) + ".aws.cognee.ai"
	}
	authName, authPrefix := "X-Api-Key", ""
	switch targetOpt(opt, "auth", "api_key") {
	case "api_key":
	case "bearer":
		authName, authPrefix = "Authorization", "Bearer "
	default:
		return nil, fmt.Errorf("export: cognee: target auth %q: want api_key or bearer", opt.Target["auth"])
	}
	c, err := newClient("cognee", "COGNEE_API_KEY", base, opt, authName, authPrefix)
	if err != nil {
		return nil, err
	}
	// A self-hosted Cognee may run without authentication, so no key is
	// required here.
	r, err := startRun("cognee", in, opt, "dataset="+dataset)
	if err != nil {
		return nil, err
	}
	docs := cogneeDocs(in)
	wants := make([]want, len(docs))
	for i, d := range docs {
		wants[i] = want{d.key, format.HashText(d.content)}
	}
	steps, deletes, err := r.plan(wants, nil)
	if err != nil {
		return r.finish(err)
	}
	added := 0
	for _, s := range steps {
		d, w := docs[s.idx], wants[s.idx]
		if s.action == ActionSkip {
			r.skipped(w.key, s.old.RemoteID)
			continue
		}
		id, err := cogneeAdd(ctx, c, dataset, d)
		if err != nil {
			return r.finish(err)
		}
		added++
		if s.action == ActionCreate {
			r.created(w.key, w.hash, id)
			continue
		}
		// Added the new version first; now remove the old one.
		if err := cogneeDelete(ctx, c, s.old.RemoteID); err != nil {
			r.led.put(w.key, w.hash, id)
			return r.finish(fmt.Errorf("%w (new version of %s is in, old %s is not deleted)", err, w.key, s.old.RemoteID))
		}
		r.updated(w.key, w.hash, id)
	}
	for _, key := range deletes {
		old, _ := r.led.get(key)
		if err := cogneeDelete(ctx, c, old.RemoteID); err != nil {
			return r.finish(err)
		}
		r.deleted(key, old.RemoteID)
	}
	if added > 0 {
		body := map[string]any{"datasets": []string{dataset}, "runInBackground": true}
		if err := c.json(ctx, http.MethodPost, "/api/v1/cognify", body, nil); err != nil {
			return r.finish(err)
		}
		r.record("cognify:"+dataset, ActionCognify, "")
	}
	return r.finish(nil)
}

type cogneeRunInfo struct {
	DatasetID         string   `json:"dataset_id"`
	DataIDs           []string `json:"data_ids"`
	DataIngestionInfo []struct {
		DataID string `json:"data_id"`
	} `json:"data_ingestion_info"`
}

// cogneeAdd uploads one document and returns "<dataset_id>/<data_id>".
func cogneeAdd(ctx context.Context, c *client, dataset string, d cogneeDoc) (string, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="data"; filename=%q`, d.filename))
	h.Set("Content-Type", "text/plain; charset=utf-8")
	part, err := mw.CreatePart(h)
	if err != nil {
		return "", err
	}
	if _, err := part.Write([]byte(d.content)); err != nil {
		return "", err
	}
	if err := mw.WriteField("datasetName", dataset); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}
	var info cogneeRunInfo
	if err := c.do(ctx, http.MethodPost, "/api/v1/add", &buf, mw.FormDataContentType(), &info); err != nil {
		return "", err
	}
	if c.dry {
		return "", nil
	}
	dataID := ""
	if len(info.DataIDs) > 0 {
		dataID = info.DataIDs[0]
	} else if len(info.DataIngestionInfo) > 0 {
		dataID = info.DataIngestionInfo[0].DataID
	}
	if info.DatasetID == "" || dataID == "" {
		return "", fmt.Errorf("export: cognee: add for %s answered no dataset_id/data id", d.key)
	}
	return info.DatasetID + "/" + dataID, nil
}

// cogneeDelete removes one data item; one that is already gone is not an
// error.
func cogneeDelete(ctx context.Context, c *client, remote string) error {
	ds, data, ok := strings.Cut(remote, "/")
	if !ok || ds == "" || data == "" {
		return nil // nothing was recorded remotely (dry run or failed add)
	}
	err := c.json(ctx, http.MethodDelete, "/api/v1/datasets/"+pathID(ds)+"/data/"+pathID(data), nil, nil)
	if err != nil && !isStatus(err, http.StatusNotFound) {
		return err
	}
	return nil
}
