package api

import (
	"errors"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rclsilver/chatgpt-agent/internal/immich"
	"github.com/rclsilver/chatgpt-agent/internal/store"
)

// webMimeTypes are the formats ChatGPT accepts as-is.
var webMimeTypes = map[string]bool{
	"image/jpeg": true,
	"image/png":  true,
	"image/webp": true,
	"image/gif":  true,
}

func (s *server) immichPeople(w http.ResponseWriter, r *http.Request) {
	page, ok := pageParam(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid_page", nil)
		return
	}
	ctx, cancel := jsonCtx(r)
	defer cancel()
	people, hasNext, err := s.Immich.ListPeople(ctx, page)
	if err != nil {
		writeError(w, r, err)
		return
	}
	out := struct {
		People  []immichPersonJSON `json:"people"`
		HasNext bool               `json:"hasNext"`
	}{immichPeopleJSON(people), hasNext}
	writeJSON(w, http.StatusOK, out)
}

// maxSearchQuery is the longest people search query accepted, in runes.
const maxSearchQuery = 100

// searchImmichPeople forwards ?q= (trimmed, 1–maxSearchQuery runes) to
// Immich's name search and answers {"people":[{"id","name"}]}.
func (s *server) searchImmichPeople(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if n := utf8.RuneCountInString(q); n == 0 || n > maxSearchQuery {
		writeJSONError(w, http.StatusBadRequest, "invalid_query", nil)
		return
	}
	ctx, cancel := jsonCtx(r)
	defer cancel()
	people, err := s.Immich.SearchPeople(ctx, q)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		People []immichPersonJSON `json:"people"`
	}{immichPeopleJSON(people)})
}

type immichPersonJSON struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func immichPeopleJSON(people []immich.Person) []immichPersonJSON {
	out := make([]immichPersonJSON, len(people))
	for i, p := range people {
		out[i] = immichPersonJSON{p.ID, p.Name}
	}
	return out
}

func (s *server) personThumbnail(w http.ResponseWriter, r *http.Request) {
	s.thumbnail(w, r, immich.PersonThumbnailPath)
}

func (s *server) assetThumbnail(w http.ResponseWriter, r *http.Request) {
	s.thumbnail(w, r, immich.AssetThumbnailPath)
}

func (s *server) thumbnail(w http.ResponseWriter, r *http.Request, pathFor func(string) (string, error)) {
	p, err := pathFor(r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	resp, err := s.Immich.Stream(r.Context(), p)
	if err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	stream(w, r, resp)
}

// assetFile serves the bytes to drop into ChatGPT, never a downgraded
// rendition: the original when it is a web format of at most MaxSendBytes,
// else Immich's fullsize JPEG. Immich only has a fullsize file for non-web
// formats (HEIC, RAW…) when enabled, and redirects otherwise: that becomes
// 422 {"error":"no_fullsize","reason":"too_large"|"unsupported_format"};
// so does a 404 on the fullsize request.
//
// A FileSize of 0 means Immich has no size in EXIF; the original is requested
// then, and if Immich's Content-Length exceeds MaxSendBytes it is dropped in
// favour of the fullsize rule above. An original without Content-Length is
// streamed as is.
func (s *server) assetFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := immich.CheckID(id); err != nil {
		writeError(w, r, err)
		return
	}
	ctx, cancel := jsonCtx(r)
	asset, err := s.Immich.GetAsset(ctx, id)
	cancel()
	if err != nil {
		writeError(w, r, err)
		return
	}

	web := webMimeTypes[strings.ToLower(asset.OriginalMimeType)]
	useOriginal := web && asset.FileSize <= MaxSendBytes
	var resp *http.Response
	if useOriginal {
		resp, err = s.Immich.Stream(r.Context(), mustPath(immich.AssetOriginalPath(id)))
		if err == nil && asset.FileSize == 0 && resp.ContentLength > MaxSendBytes {
			resp.Body.Close()
			useOriginal = false
		}
	}
	source := "original"
	if !useOriginal {
		source = "fullsize"
		resp, err = s.Immich.Stream(r.Context(), mustPath(immich.AssetFullsizePath(id)))
	}
	// The asset exists (GetAsset succeeded): a missing fullsize file, as a
	// redirect (ErrNoRendition) or a 404, is "no fullsize", never "not found".
	if errors.Is(err, immich.ErrNotFound) && !useOriginal {
		reason := "unsupported_format"
		if web {
			reason = "too_large"
		}
		writeJSONError(w, http.StatusUnprocessableEntity, "no_fullsize", map[string]string{"reason": reason})
		return
	}
	if err != nil {
		writeError(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Disposition", contentDisposition(asset.OriginalFileName, !useOriginal))
	h.Set("X-Chatgpt-Agent-Source", source)
	stream(w, r, resp)
}

// mustPath unwraps a path helper whose id was already validated.
func mustPath(p string, err error) string {
	if err != nil {
		panic(err)
	}
	return p
}

// contentDisposition builds an attachment header from the original file name:
// base name only, control characters removed, "photo" when nothing is left;
// the extension becomes .jpg for a fullsize rendition.
func contentDisposition(original string, fullsize bool) string {
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ReplaceAll(original, `\`, "/"))
	name = strings.TrimSpace(path.Base(name))
	if name == "." || name == ".." || name == "/" {
		name = ""
	}
	if fullsize {
		name = strings.TrimSuffix(name, path.Ext(name))
	}
	if name == "" {
		name = "photo"
	}
	if fullsize {
		name += ".jpg"
	}
	if v := mime.FormatMediaType("attachment", map[string]string{"filename": name}); v != "" {
		return v
	}
	return "attachment"
}

// maxPersonName is the longest display name accepted, in runes.
const maxPersonName = 200

type personJSON struct {
	ImmichID string `json:"immichId"`
	Name     string `json:"name"`
}

func (s *server) listPeople(w http.ResponseWriter, r *http.Request) {
	people, err := s.Store.ListPeople(r.Context())
	if err != nil {
		writeError(w, r, err)
		return
	}
	out := make([]personJSON, len(people))
	for i, p := range people {
		out[i] = personJSON{p.ImmichID, p.Name}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) addPerson(w http.ResponseWriter, r *http.Request) {
	var in personJSON
	if err := readJSON(w, r, &in); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_body", nil)
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if err := immich.CheckID(in.ImmichID); err != nil {
		writeError(w, r, err)
		return
	}
	if in.Name == "" || utf8.RuneCountInString(in.Name) > maxPersonName {
		writeJSONError(w, http.StatusBadRequest, "invalid_body", nil)
		return
	}
	if err := s.Store.AddPerson(r.Context(), store.Person{ImmichID: in.ImmichID, Name: in.Name}); err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, in)
}

func (s *server) deletePerson(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := immich.CheckID(id); err != nil {
		writeError(w, r, err)
		return
	}
	noContentUnlessFailed(w, r, s.Store.DeletePerson(r.Context(), id))
}

func (s *server) personAssets(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	page, ok := pageParam(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid_page", nil)
		return
	}
	ctx, cancel := jsonCtx(r)
	defer cancel()
	assets, next, err := s.Immich.PersonAssets(ctx, id, page)
	if err != nil {
		writeError(w, r, err)
		return
	}
	saved, err := s.Store.ListSaved(r.Context(), id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	isSaved := make(map[string]bool, len(saved))
	for _, a := range saved {
		isSaved[a] = true
	}
	type asset struct {
		ID      string    `json:"id"`
		TakenAt time.Time `json:"takenAt"`
		Saved   bool      `json:"saved"`
	}
	out := struct {
		Assets   []asset `json:"assets"`
		NextPage int     `json:"nextPage"`
	}{Assets: make([]asset, len(assets)), NextPage: next}
	for i, a := range assets {
		out.Assets[i] = asset{a.ID, a.TakenAt, isSaved[a.ID]}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) listSaved(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := immich.CheckID(id); err != nil {
		writeError(w, r, err)
		return
	}
	saved, err := s.Store.ListSaved(r.Context(), id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *server) save(w http.ResponseWriter, r *http.Request) {
	personID, assetID, ok := savedIDs(w, r)
	if !ok {
		return
	}
	if err := s.Store.SavePhoto(r.Context(), personID, assetID); err != nil {
		writeError(w, r, err) // ErrNotFound: person not registered
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) unsave(w http.ResponseWriter, r *http.Request) {
	personID, assetID, ok := savedIDs(w, r)
	if !ok {
		return
	}
	noContentUnlessFailed(w, r, s.Store.UnsavePhoto(r.Context(), personID, assetID))
}

func savedIDs(w http.ResponseWriter, r *http.Request) (personID, assetID string, ok bool) {
	personID, assetID = r.PathValue("id"), r.PathValue("assetId")
	for _, id := range []string{personID, assetID} {
		if err := immich.CheckID(id); err != nil {
			writeError(w, r, err)
			return "", "", false
		}
	}
	return personID, assetID, true
}

// noContentUnlessFailed answers an idempotent DELETE: 204 when the row was
// removed or was already gone.
func noContentUnlessFailed(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
