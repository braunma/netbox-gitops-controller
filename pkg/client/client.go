// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/braunma/netbox-gitops-controller/internal/constants"
	"github.com/braunma/netbox-gitops-controller/pkg/utils"
)

// NetBoxClient handles all NetBox API operations
type NetBoxClient struct {
	baseURL    string
	token      string
	httpClient *http.Client
	cache      *CacheManager
	tagManager *TagManager
	logger     *utils.Logger
	recorder   *ChangeRecorder
	dryRun     bool
	// readOnly refuses every request but a read (see SetReadOnly).
	readOnly     bool
	managedTagID int
	// managedTagMissing is set by a dry run that found no managed tag in
	// NetBox: nothing can carry it, so there is nothing to prune.
	managedTagMissing bool
	// version is the NetBox release reported by /api/status/, learned by
	// CheckVersion. The zero value means "not determined".
	version NetBoxVersion

	// seen records the IDs of objects reconciled this run, keyed by
	// "app/endpoint". Prune uses it to tell declared objects apart from
	// orphans. incomplete marks endpoints where a declared object was
	// skipped (e.g. a missing dependency); Prune leaves those endpoints
	// alone so a transient skip never deletes a managed object. Both are
	// guarded by seenMu.
	seenMu     sync.Mutex
	seen       map[string]map[int]bool
	incomplete map[string]bool
	// referenced records objects that something reconciled this run points at,
	// keyed by "app/endpoint". Prune refuses to delete them: an object still in
	// use is not an orphan, whatever the YAML no longer says about it.
	referenced map[string]map[int]bool
	// schemas memoises the OPTIONS response of each endpoint, so live
	// validation asks the server what it accepts once rather than per object.
	schemas schemaCache
	// components holds the per-parent snapshots PreloadComponents takes.
	components componentIndex
	// pageSize is the limit sent with every list request.
	pageSize int
	// stateTagID is the ID of the sync state tag once ReadSyncState or a
	// write has seen it; 0 while it is not known to exist.
	stateTagID int
	// requests counts the HTTP requests sent to NetBox, retries included.
	requests atomic.Int64
}

// envIsTrue reports whether an environment variable is set to something that
// means yes. Accepts what strconv.ParseBool does, plus "yes" and "on", so a
// config file written by hand behaves the way it reads.
func envIsTrue(name string) bool {
	value := strings.TrimSpace(strings.ToLower(os.Getenv(name)))
	switch value {
	case "":
		return false
	case "yes", "on":
		return true
	}
	parsed, err := strconv.ParseBool(value)
	return err == nil && parsed
}

// NewClient creates a new NetBox API client.
//
// TLS certificates are verified. A NetBox behind a self-signed or internal CA
// certificate can opt out with IGNORE_SSL_ERRORS, which is loud about it:
// the alternative — the unconditional skip this had before — silently
// accepted any certificate against production too.
func NewClient(baseURL, token string, dryRun bool) (*NetBoxClient, error) {
	logger := utils.NewLogger(dryRun)

	skipVerify := envIsTrue("IGNORE_SSL_ERRORS")
	if skipVerify {
		logger.Warning("IGNORE_SSL_ERRORS is set: the NetBox TLS certificate will not be verified")
	}

	pageSize, err := pageSizeFromEnv()
	if err != nil {
		return nil, err
	}

	httpClient := &http.Client{
		Timeout:   requestTimeout(pageSize),
		Transport: newTransport(skipVerify),
	}

	client := &NetBoxClient{
		baseURL:    baseURL,
		token:      token,
		httpClient: httpClient,
		logger:     logger,
		dryRun:     dryRun,
		pageSize:   pageSize,
	}

	client.cache = NewCacheManager(client)
	client.tagManager = NewTagManager(client)

	// Ensure managed tag exists
	tagID, err := client.tagManager.Ensure(constants.ManagedTagSlug)
	if err != nil {
		return nil, fmt.Errorf("failed to ensure managed tag: %w", err)
	}
	client.managedTagID = tagID

	return client, nil
}

// Object represents a generic NetBox object
type Object map[string]interface{}

const (
	// maxRetries is the number of additional attempts after a transient failure.
	maxRetries = 3
	// defaultPageSize overrides NetBox's default page size (50) for list
	// requests. 1000 is NetBox's default MAX_PAGE_SIZE; an instance configured
	// with a lower maximum caps the page and links the next one, which List
	// follows, so a value above the server's limit costs requests, not results.
	defaultPageSize = 1000
)

// requestTimeout is the HTTP timeout for a client that lists pageSize objects
// per request: 30 seconds for up to 250 objects, the page size the timeout
// was chosen for, and proportionally more for a larger page, so that raising
// the page size does not turn a slow but working instance into timeouts.
func requestTimeout(pageSize int) time.Duration {
	const base, basePage = 30 * time.Second, 250
	if pageSize <= basePage {
		return base
	}
	return base * time.Duration(pageSize) / basePage
}

// pageSizeEnv overrides defaultPageSize, for an instance whose large pages are
// slow enough to approach the request timeout.
const pageSizeEnv = "NETBOX_PAGE_SIZE"

func pageSizeFromEnv() (int, error) {
	raw := strings.TrimSpace(os.Getenv(pageSizeEnv))
	if raw == "" {
		return defaultPageSize, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s is %q; it must be a whole number of at least 1", pageSizeEnv, raw)
	}
	return n, nil
}

// newTransport returns the HTTP transport for NetBox requests: Go's default
// transport (dial, TLS handshake and idle timeouts, keep-alive, HTTP/2) with
// the TLS verification choice applied.
//
// Proxy is cleared on purpose. The client has never honoured HTTP(S)_PROXY,
// and a NetBox reached directly today must not start being sent through a
// proxy that happens to be set in a CI job's environment.
//
// The idle pool per host is raised above the default of 2 so that the
// concurrent cache loads at startup keep their connections for reuse instead
// of reconnecting (and re-doing the TLS handshake) for every request.
func newTransport(skipVerify bool) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.TLSClientConfig = &tls.Config{InsecureSkipVerify: skipVerify} // #nosec G402 -- opt-in, warned about, for self-signed dev instances
	t.MaxIdleConnsPerHost = cacheLoadConcurrency * 2
	return t
}

// listExcludes names the list endpoints whose objects carry a rendered
// config_context. NetBox computes it for every object of every page — merging
// all config contexts that apply, per device — which dominates the cost of
// listing devices and VMs. Nothing here reads it (local_context_data, the part
// a payload may set, is a separate field and is still returned), so list
// requests ask NetBox to leave it out. Get of a single object is unaffected.
var listExcludes = map[string]string{
	"/api/dcim/devices/":                    "config_context",
	"/api/virtualization/virtual-machines/": "config_context",
}

// RequestCount reports how many HTTP requests the client has sent to NetBox,
// retries included.
func (c *NetBoxClient) RequestCount() int64 {
	return c.requests.Load()
}

// retryBaseDelay is doubled after each failed attempt (1s, 2s, 4s).
// Variable so tests can shorten it.
var retryBaseDelay = 1 * time.Second

// APIError is a response NetBox answered with an error status.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string { return fmt.Sprintf("API error %d: %s", e.Status, e.Body) }

// isRetryableStatus reports whether a response status may be retried.
// HTTP 429 is retryable for all methods. 5xx responses are retryable except
// for POST: the server may already have processed the creation, and a retry
// could create a duplicate object. Network errors (no response at all) are
// always retried by doWithRetry.
func isRetryableStatus(method string, statusCode int) bool {
	if statusCode == http.StatusTooManyRequests {
		return true
	}
	if statusCode >= 500 {
		return method != "POST"
	}
	return false
}

// doWithRetry executes an HTTP request, retrying transient failures with
// exponential backoff. The request is rebuilt on every attempt because the
// body reader is consumed. It returns the response status code and body.
func (c *NetBoxClient) doWithRetry(method, requestURL string, jsonBody []byte) (int, []byte, error) {
	var lastErr error

	for attempt := 0; ; attempt++ {
		var bodyReader io.Reader
		if jsonBody != nil {
			bodyReader = bytes.NewReader(jsonBody)
		}

		req, err := http.NewRequest(method, requestURL, bodyReader)
		if err != nil {
			return 0, nil, fmt.Errorf("failed to create request: %w", err)
		}
		req.Header.Set("Authorization", c.authHeader())
		req.Header.Set("Accept", "application/json")
		if jsonBody != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		c.requests.Add(1)
		resp, err := c.httpClient.Do(req)
		if err == nil {
			respBody, readErr := io.ReadAll(resp.Body)
			resp.Body.Close()
			if readErr != nil {
				err = fmt.Errorf("failed to read response: %w", readErr)
			} else if !isRetryableStatus(method, resp.StatusCode) {
				return resp.StatusCode, respBody, nil
			} else {
				err = fmt.Errorf("API error %d: %s", resp.StatusCode, string(respBody))
			}
		} else {
			err = fmt.Errorf("request failed: %w", err)
		}

		lastErr = err
		if attempt >= maxRetries {
			break
		}

		delay := retryBaseDelay << attempt
		c.logger.Warning("Transient error on %s %s (attempt %d/%d), retrying in %s: %v",
			method, requestURL, attempt+1, maxRetries+1, delay, err)
		time.Sleep(delay)
	}

	return 0, nil, fmt.Errorf("giving up after %d attempts: %w", maxRetries+1, lastErr)
}

// netboxV2TokenPrefix marks a NetBox 4.5+ "v2" API token. Such a token is
// presented whole as "Bearer nbt_<key>.<secret>", while the older v1 token is
// sent as "Token <key>". The prefix on the token itself is what tells them
// apart, so an operator can paste whichever their NetBox issued without
// configuring anything else.
//
// This matters for containerised deployments: the official NetBox image's
// bootstrap only ever creates a v2 token, and v1 tokens are removed entirely
// in NetBox 4.7.
const netboxV2TokenPrefix = "nbt_"

// authHeader returns the Authorization header value for the configured token.
func (c *NetBoxClient) authHeader() string {
	if strings.HasPrefix(c.token, netboxV2TokenPrefix) {
		return "Bearer " + c.token
	}
	return "Token " + c.token
}

// Request makes an HTTP request to the NetBox API
func (c *NetBoxClient) Request(method, path string, body interface{}) (Object, error) {
	requestURL := c.baseURL + path

	var jsonBody []byte
	if body != nil {
		var err error
		jsonBody, err = json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal request body: %w", err)
		}
	}

	if c.dryRun && (method == "POST" || method == "PATCH" || method == "PUT" || method == "DELETE") {
		c.logger.DryRun(method, path)
		return Object{"id": 0}, nil
	}

	// After the dry-run answer: a planning client that is also read-only
	// plans its writes, and whatever would really be sent is refused.
	if c.readOnly && method != "GET" && method != "OPTIONS" {
		return nil, fmt.Errorf("refusing %s %s: this run only reads NetBox", method, path)
	}

	statusCode, respBody, err := c.doWithRetry(method, requestURL, jsonBody)

	// A write to an object's detail path may have changed or removed it --
	// even when it failed, a timeout leaves that unknown -- so a component
	// snapshot must not answer for it any more. Forgetting is always safe: it
	// only sends the next lookup of the object to NetBox.
	if method != "GET" && method != "POST" && method != "OPTIONS" {
		c.components.forgetPath(path)
	}

	if err != nil {
		return nil, err
	}

	if statusCode >= 400 {
		return nil, &APIError{Status: statusCode, Body: string(respBody)}
	}

	if len(respBody) == 0 {
		return nil, nil
	}

	var result Object
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal response: %w", err)
	}

	return result, nil
}

// List makes a GET request and returns a list of objects, following the
// pagination links until all pages are fetched. NetBox paginates list
// responses (default page size: 50), so reading only the first page would
// silently truncate results in larger environments.
func (c *NetBoxClient) List(path string, filters map[string]interface{}) ([]Object, error) {
	queryParams := url.Values{}
	for k, v := range filters {
		// A list of values repeats the filter, which NetBox reads as "any
		// of": device_id=1&device_id=2.
		if ids, ok := v.([]int); ok {
			for _, id := range ids {
				queryParams.Add(k, strconv.Itoa(id))
			}
			continue
		}
		if values, ok := v.([]string); ok {
			for _, value := range values {
				queryParams.Add(k, value)
			}
			continue
		}
		queryParams.Add(k, fmt.Sprintf("%v", v))
	}
	if queryParams.Get("limit") == "" {
		pageSize := c.pageSize
		if pageSize <= 0 {
			pageSize = defaultPageSize
		}
		queryParams.Set("limit", strconv.Itoa(pageSize))
	}
	if exclude, ok := listExcludes[path]; ok && queryParams.Get("exclude") == "" {
		queryParams.Set("exclude", exclude)
	}
	requestURL := c.baseURL + path + "?" + queryParams.Encode()

	var allResults []Object

	for requestURL != "" {
		statusCode, respBody, err := c.doWithRetry("GET", requestURL, nil)
		if err != nil {
			return nil, err
		}

		if statusCode >= 400 {
			return nil, &APIError{Status: statusCode, Body: string(respBody)}
		}

		var result struct {
			Results []Object `json:"results"`
			Next    *string  `json:"next"`
		}

		if err := json.Unmarshal(respBody, &result); err != nil {
			// Try unmarshaling as direct array (non-paginated endpoint)
			var directResults []Object
			if err2 := json.Unmarshal(respBody, &directResults); err2 == nil {
				return append(allResults, directResults...), nil
			}
			return nil, fmt.Errorf("failed to unmarshal response: %w", err)
		}

		allResults = append(allResults, result.Results...)

		if result.Next != nil && *result.Next != "" {
			requestURL = *result.Next
		} else {
			requestURL = ""
		}
	}

	return allResults, nil
}

// Get retrieves a single object by ID
func (c *NetBoxClient) Get(app, endpoint string, id int) (Object, error) {
	path := fmt.Sprintf("/api/%s/%s/%d/", app, endpoint, id)
	return c.Request("GET", path, nil)
}

// Filter retrieves objects matching the given filters
func (c *NetBoxClient) Filter(app, endpoint string, filters map[string]interface{}) ([]Object, error) {
	path := fmt.Sprintf("/api/%s/%s/", app, endpoint)
	return c.List(path, filters)
}

// Create creates a new object
func (c *NetBoxClient) Create(app, endpoint string, data map[string]interface{}) (Object, error) {
	obj, err := c.create(app, endpoint, data)
	if err == nil {
		c.Recorder().Record(ChangeRecord{
			Action: ActionCreate, App: app, Endpoint: endpoint,
			Object: objectLabel(data), Fields: data,
		})
	}
	return obj, err
}

// create issues the POST without recording; Apply records with a better label.
func (c *NetBoxClient) create(app, endpoint string, data map[string]interface{}) (Object, error) {
	path := fmt.Sprintf("/api/%s/%s/", app, endpoint)
	// Before the request: whether it succeeds, fails or times out, a list
	// taken earlier can no longer be trusted to hold every object of that name.
	c.components.wrote(app, endpoint, data)
	return c.Request("POST", path, data)
}

// Update updates an existing object
func (c *NetBoxClient) Update(app, endpoint string, id int, data map[string]interface{}) error {
	err := c.update(app, endpoint, id, data)
	if err == nil {
		c.Recorder().Record(ChangeRecord{
			Action: ActionUpdate, App: app, Endpoint: endpoint,
			Object: fmt.Sprintf("id=%d", id), Fields: data, ID: id,
		})
	}
	return err
}

// update issues the PATCH without recording; Apply records with a better label.
func (c *NetBoxClient) update(app, endpoint string, id int, data map[string]interface{}) error {
	path := fmt.Sprintf("/api/%s/%s/%d/", app, endpoint, id)
	// A rename gives the object a name a snapshot may hold for another.
	c.components.wrote(app, endpoint, data)
	_, err := c.Request("PATCH", path, data)
	return err
}

// Delete deletes an object
func (c *NetBoxClient) Delete(app, endpoint string, id int) error {
	path := fmt.Sprintf("/api/%s/%s/%d/", app, endpoint, id)
	_, err := c.Request("DELETE", path, nil)
	if err == nil {
		c.Recorder().Record(ChangeRecord{
			Action: ActionDelete, App: app, Endpoint: endpoint,
			Object: fmt.Sprintf("id=%d", id), ID: id,
		})
	}
	return err
}

// Apply creates or updates an object (idempotent). The object is looked up
// by lookup: none found is created, one found is updated, and more than one
// is an error: Apply never guesses which of them is meant.
func (c *NetBoxClient) Apply(app, endpoint string, lookup, payload map[string]interface{}) (Object, error) {
	return c.apply(app, endpoint, lookup, payload, "", Fallback{})
}

// Fallback is what ApplyWith does beyond Apply when the lookup alone does not
// say which object is meant. Both hooks see only what the one lookup request
// returned, so an object the lookup finds costs no request more than Apply.
type Fallback struct {
	// Select narrows what the lookup found to the objects it means (a VLAN
	// group's slug within its declared scope); nil keeps every one.
	Select func(found []Object) []Object
	// Miss is asked when nothing is left after Select. It returns the one
	// object to update instead, or nil to create; an error stops the object
	// before anything is written for it. found is what the lookup returned
	// before Select. It is not asked for a lookup scoped by a reference that
	// is only planned in this run: that object is new.
	Miss func(found []Object) (Object, error)
}

// ApplyWith is Apply with a fallback for the objects the lookup does not
// identify by itself (see Fallback). With an empty Fallback it is Apply.
func (c *NetBoxClient) ApplyWith(app, endpoint string, lookup, payload map[string]interface{}, fallback Fallback) (Object, error) {
	return c.apply(app, endpoint, lookup, payload, "", fallback)
}

// ApplyByID updates the object with the given ID, or creates it when NetBox
// no longer has it, like Apply with the lookup {"id": id}. label names the
// object in the log and the plan; "" names it by the payload's name, which a
// type without a name (an IP range) does not have.
func (c *NetBoxClient) ApplyByID(app, endpoint string, id int, label string, payload map[string]interface{}) (Object, error) {
	return c.apply(app, endpoint, map[string]interface{}{"id": id}, payload, label, Fallback{})
}

// CreateNew creates an object the caller already knows to be new (the match
// found nothing for it), without looking it up first: a second lookup could
// land on an object another declaration owns. lookup is not sent; it names
// the object in the log and the plan exactly as Apply's create would.
func (c *NetBoxClient) CreateNew(app, endpoint string, lookup, payload map[string]interface{}) (Object, error) {
	payload = c.prepare(endpoint, lookup, payload)
	return c.createRecorded(app, endpoint, lookup, payload, c.recordLabel(lookup, payload))
}

// prepare is what every write of Apply and CreateNew does to the payload
// first: the managed tag, trimmed strings, and the references it carries.
func (c *NetBoxClient) prepare(endpoint string, lookup, payload map[string]interface{}) map[string]interface{} {
	// Inject managed tag, except on endpoints whose objects are not taggable
	// (NetBox would reject an unknown `tags` field).
	if !constants.UntaggableEndpoints[endpoint] {
		payload = c.tagManager.InjectTag(payload, c.managedTagID)
	}

	payload = trimStringValues(payload)

	c.logger.Debug("  → Applying %s with lookup: %v", endpoint, lookup)
	c.markReferenced(payload)
	return payload
}

// createRecorded creates an object and records it: the one create path of
// Apply and CreateNew, so both log, plan and remember a create alike.
func (c *NetBoxClient) createRecorded(app, endpoint string, lookup, payload map[string]interface{}, label string) (Object, error) {
	c.logger.Success("  ✓ Creating %s: %v", endpoint, label)
	c.printDiff("CREATE", nil, payload)
	obj, err := c.create(app, endpoint, payload)
	if err != nil {
		return nil, err
	}
	c.Recorder().Record(ChangeRecord{
		Action: ActionCreate, App: app, Endpoint: endpoint,
		Object: label, Fields: payload, Lookup: lookup,
	})
	c.markSeen(app, endpoint, utils.GetIDFromObject(obj))
	return obj, nil
}

// apply is Apply with an optional label ("" for recordLabel) and fallback.
func (c *NetBoxClient) apply(app, endpoint string, lookup, payload map[string]interface{}, label string, fallback Fallback) (Object, error) {
	payload = c.prepare(endpoint, lookup, payload)
	if label == "" {
		label = c.recordLabel(lookup, payload)
	}

	// A lookup scoped by a reference that does not exist yet cannot match
	// anything, so skip the query and plan a create. This happens in --dry-run
	// against an empty NetBox: an object planned but never written is
	// registered with id 0, and NetBox rejects "site_id=0" as an invalid
	// choice rather than returning an empty result — which used to abort the
	// first dry-run, the very run the documentation tells you to start with.
	// In a real apply the referenced object has been created, so its id is
	// never 0 and this never triggers.
	var existing []Object
	if unresolved, ok := unresolvedReference(lookup); ok {
		c.logger.Debug("  → %s is scoped by %s, which is only planned in this run; treating as new", endpoint, unresolved)
	} else {
		if preloaded, ok := c.components.lookup(app, endpoint, lookup); ok {
			existing = preloaded
		} else {
			var err error
			existing, err = c.Filter(app, endpoint, lookup)
			if err != nil {
				return nil, fmt.Errorf("failed to filter objects: %w", err)
			}
		}
		found := existing
		if fallback.Select != nil {
			existing = fallback.Select(found)
		}
		if len(existing) == 0 && fallback.Miss != nil {
			obj, err := fallback.Miss(found)
			if err != nil {
				return nil, err
			}
			if obj != nil {
				existing = []Object{obj}
			}
		}
	}

	if len(existing) == 0 {
		return c.createRecorded(app, endpoint, lookup, payload, label)
	}
	if len(existing) > 1 {
		return nil, ambiguousError(endpoint, label, lookup, existing)
	}

	// Update the one existing object
	obj := existing[0]
	objID := utils.GetIDFromObject(obj)
	if objID == 0 {
		// Enhanced error message with object details for debugging
		c.logger.Error("Failed to extract ID from object: %+v", nil, obj)
		if idVal, exists := obj["id"]; exists {
			c.logger.Error("ID field exists but has unexpected type: %T with value: %v", nil, idVal, idVal)
		} else {
			c.logger.Error("ID field does not exist in object. Available fields: %v", nil, getObjectKeys(obj))
		}
		return nil, fmt.Errorf("object has no ID (type: %s)", endpoint)
	}

	// Mark the object as reconciled so Prune does not treat it as an orphan,
	// whether or not it ends up changing below.
	c.markSeen(app, endpoint, objID)

	// Calculate diff
	changes := c.calculateDiff(obj, payload)
	if len(changes) > 0 {
		c.clearHalfAssignments(endpoint, objID, obj, payload, changes)
		c.fitModeToVLANs(endpoint, objID, obj, payload, changes)
		c.logger.Info("  ⟳ Updating %s (ID: %d): %v", endpoint, objID, label)
		c.printDiff("UPDATE", obj, changes)
		if err := c.update(app, endpoint, objID, changes); err != nil {
			return nil, fmt.Errorf("failed to update object: %w", err)
		}
		c.Recorder().Record(ChangeRecord{
			Action: ActionUpdate, App: app, Endpoint: endpoint,
			Object: label, Fields: changes,
			ID: objID, Lookup: lookup, Before: valuesOf(obj, changes),
		})
		c.logger.Success("  ✓ Update complete")
	} else {
		c.logger.Debug("  = No changes for %s (ID: %d)", endpoint, objID)
		c.Recorder().Record(ChangeRecord{
			Action: ActionUnchanged, App: app, Endpoint: endpoint,
			Object: label, ID: objID, Lookup: lookup,
		})
	}

	return obj, nil
}

// valuesOf returns what an object holds in each of the given fields.
func valuesOf(obj Object, fields map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(fields))
	for key := range fields {
		out[key] = obj[key]
	}
	return out
}

// clearHalfAssignments adds to changes the clearing of every generic
// reference the existing object holds only half of: a `<x>_type` that is set
// while its `<x>_id` is null. NetBox validates the whole object on every
// write and rejects such an object with "<x>_id: This field cannot be null.",
// so without this not even a tag could be added to it. An IP address whose
// interface is gone can be left like this. The reference points at nothing,
// so clearing its type loses nothing. A reference the payload sets itself is
// left to the payload.
func (c *NetBoxClient) clearHalfAssignments(endpoint string, objID int, existing Object, payload, changes map[string]interface{}) {
	for key, typ := range existing {
		prefix, ok := strings.CutSuffix(key, "_type")
		if !ok || typ == nil {
			continue
		}
		idKey := prefix + "_id"
		id, present := existing[idKey]
		if !present || id != nil {
			continue
		}
		if _, set := payload[key]; set {
			continue
		}
		if _, set := payload[idKey]; set {
			continue
		}
		c.logger.Warning("  %s (ID: %d) has %s %v but no %s; clearing it, as NetBox rejects any change to the object otherwise", endpoint, objID, key, typ, idKey)
		changes[key] = nil
	}
}

// fitModeToVLANs sets an interface's 802.1Q mode to one that allows the VLANs
// it already holds. NetBox can hold an interface with tagged VLANs but no mode
// (or mode access or tagged-all), or with an untagged VLAN but no mode, and
// rejects every change to it with "Interface mode does not support tagged
// vlans". Clearing the VLANs would lose them, so the mode is raised instead:
// to tagged when it has tagged VLANs, to access when it only has an untagged
// one. A mode the payload sets itself is left to the payload.
func (c *NetBoxClient) fitModeToVLANs(endpoint string, objID int, existing Object, payload, changes map[string]interface{}) {
	if endpoint != "interfaces" {
		return
	}
	if _, set := payload["mode"]; set {
		return
	}
	mode := ""
	switch m := existing["mode"].(type) {
	case string:
		mode = m
	case map[string]interface{}:
		mode, _ = m["value"].(string)
	}
	tagged, _ := existing["tagged_vlans"].([]interface{})
	want := ""
	switch {
	case len(tagged) > 0 && mode != "tagged":
		want = "tagged"
	case existing["untagged_vlan"] != nil && mode == "":
		want = "access"
	default:
		return
	}
	shown := mode
	if shown == "" {
		shown = "none"
	}
	c.logger.Warning("  interface (ID: %d) holds VLANs its mode %s does not allow; setting mode %s to keep them, as NetBox rejects any change to it otherwise", objID, shown, want)
	changes["mode"] = want
}

// trimStringValues returns a copy of the payload with leading and trailing
// whitespace removed from its string values.
//
// Django REST Framework strips whitespace from character fields on write, so a
// value ending in a newline — which a YAML block scalar produces, and which
// the community library uses for `comments` — is stored trimmed. Sending the
// untrimmed value therefore never matches what comes back, and the object is
// re-PATCHed on every run. Trimming here makes the payload say what NetBox
// will actually store; the whitespace could not have been preserved anyway.
func trimStringValues(payload map[string]interface{}) map[string]interface{} {
	trimmed := make(map[string]interface{}, len(payload))
	for key, value := range payload {
		if s, ok := value.(string); ok {
			trimmed[key] = strings.TrimSpace(s)
			continue
		}
		trimmed[key] = value
	}
	return trimmed
}

// unresolvedReference reports the first lookup key that scopes the query by a
// reference id of 0 — an object planned in this run but not yet written.
func unresolvedReference(lookup map[string]interface{}) (string, bool) {
	for key, value := range lookup {
		if !strings.HasSuffix(key, "_id") {
			continue
		}
		if n, ok := toFloat(value); ok && n == 0 {
			return key, true
		}
	}
	return "", false
}

// referenceFieldEndpoints maps the payload fields that carry an object
// reference to the endpoint that object lives at. Only unambiguous fields are
// listed: mis-attributing a reference would make Prune skip a genuine orphan,
// which is worse than missing one and letting NetBox's own foreign-key check
// catch it. Fields whose target depends on context ("group", "parent") are
// deliberately absent.
var referenceFieldEndpoints = map[string]string{
	"site":            "dcim/sites",
	"rack":            "dcim/racks",
	"device":          "dcim/devices",
	"device_type":     "dcim/device-types",
	"module_type":     "dcim/module-types",
	"platform":        "dcim/platforms",
	"manufacturer":    "dcim/manufacturers",
	"role":            "dcim/device-roles",
	"tenant":          "tenancy/tenants",
	"vrf":             "ipam/vrfs",
	"vlan":            "ipam/vlans",
	"untagged_vlan":   "ipam/vlans",
	"tagged_vlans":    "ipam/vlans",
	"cluster":         "virtualization/clusters",
	"virtual_machine": "virtualization/virtual-machines",
	"lag":             "dcim/interfaces",
	"rear_port":       "dcim/rear-ports",
	"rir":             "ipam/rirs",
	"import_targets":  "ipam/route-targets",
	"export_targets":  "ipam/route-targets",
	"sites":           "dcim/sites",
	"ipaddresses":     "ipam/ip-addresses",
}

// markReferenced records every object reference carried by an outgoing
// payload. A string value is ignored: some fields (a prefix's `role`) are sent
// as a name rather than an ID.
func (c *NetBoxClient) markReferenced(payload map[string]interface{}) {
	for key, value := range payload {
		endpoint, ok := referenceFieldEndpoints[key]
		if !ok {
			continue
		}
		for _, id := range referenceIDs(value) {
			c.markReferencedID(endpoint, id)
		}
	}

	// rear_ports (NetBox 4.5 front port terminations) nests its references one
	// level down, as {position, rear_port, rear_port_position}.
	if mappings, ok := payload["rear_ports"].([]interface{}); ok {
		for _, m := range mappings {
			entry, ok := m.(map[string]interface{})
			if !ok {
				continue
			}
			for _, id := range referenceIDs(entry["rear_port"]) {
				c.markReferencedID("dcim/rear-ports", id)
			}
		}
	}
}

// referenceIDs extracts the object IDs a payload value refers to, covering the
// scalar and list forms the reconcilers send.
func referenceIDs(value interface{}) []int {
	switch v := value.(type) {
	case int:
		if v > 0 {
			return []int{v}
		}
	case []int:
		out := make([]int, 0, len(v))
		for _, id := range v {
			if id > 0 {
				out = append(out, id)
			}
		}
		return out
	case []interface{}:
		out := make([]int, 0, len(v))
		for _, item := range v {
			if id := utils.GetIDFromObject(item); id > 0 {
				out = append(out, id)
			}
		}
		return out
	}
	return nil
}

func (c *NetBoxClient) markReferencedID(endpoint string, id int) {
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	if c.referenced == nil {
		c.referenced = make(map[string]map[int]bool)
	}
	if c.referenced[endpoint] == nil {
		c.referenced[endpoint] = make(map[int]bool)
	}
	c.referenced[endpoint][id] = true
}

// isReferenced reports whether something reconciled this run points at the
// given object.
func (c *NetBoxClient) isReferenced(app, endpoint string, id int) bool {
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	return c.referenced[app+"/"+endpoint][id]
}

// formatLookup formats lookup criteria for display
func (c *NetBoxClient) formatLookup(lookup map[string]interface{}) string {
	if name, ok := lookup["name"]; ok {
		return fmt.Sprintf("name=%v", name)
	}
	if slug, ok := lookup["slug"]; ok {
		return fmt.Sprintf("slug=%v", slug)
	}
	// Otherwise the first key in sorted order. Taking the first one Go's map
	// iteration happens to yield labelled the same object differently from
	// run to run (prefix=... one time, vrf_id=... the next), which made two
	// plans of the same state differ.
	if len(lookup) == 0 {
		return "{}"
	}
	keys := make([]string, 0, len(lookup))
	for k := range lookup {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return fmt.Sprintf("%s=%v", keys[0], lookup[keys[0]])
}

// ambiguousError is Apply's answer to a lookup that more than one object
// matches: it names the endpoint, the object, the whole lookup and every
// matching ID, so the operator can delete the ones that are not meant or the
// lookup can be made narrower.
func ambiguousError(endpoint, label string, lookup map[string]interface{}, found []Object) error {
	ids := make([]string, 0, len(found))
	for _, obj := range found {
		ids = append(ids, strconv.Itoa(utils.GetIDFromObject(obj)))
	}
	keys := make([]string, 0, len(lookup))
	for k := range lookup {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, fmt.Sprintf("%s=%v", k, lookup[k]))
	}
	return fmt.Errorf("%s %s: %d objects match the lookup %s (IDs %s), so it is not clear which one is meant;"+
		" nothing was written for it. Delete the ones that are not meant in NetBox",
		endpoint, label, len(found), strings.Join(pairs, " "), strings.Join(ids, ", "))
}

// recordLabel names an applied object in the plan. An object found by its ID
// is named by the name the payload gives it, so the plan reads as it did
// when the object was looked up by name.
func (c *NetBoxClient) recordLabel(lookup, payload map[string]interface{}) string {
	if _, byID := lookup["id"]; byID && len(lookup) == 1 {
		if name, ok := payload["name"].(string); ok && name != "" {
			return "name=" + name
		}
	}
	return c.formatLookup(lookup)
}

// printDiff prints a visual diff for pipeline console visibility
func (c *NetBoxClient) printDiff(action string, existing Object, changes map[string]interface{}) {
	if c.dryRun {
		return // Dry run already shows the action
	}

	if action == "CREATE" {
		c.logger.Debug("    ┌─ Changes ────────────────────")
		for key, val := range changes {
			if key == "tags" {
				// Every object gets the managed tag; only declared tags
				// are worth a line.
				if len(c.extractTagIDs(val)) <= 1 {
					continue
				}
				val = c.extractTagIDs(val)
			}
			c.logger.Success("    │ + %s: %v", key, c.formatValue(val))
		}
		c.logger.Debug("    └──────────────────────────────")
		return
	}

	if action == "UPDATE" {
		c.logger.Debug("    ┌─ Changes ────────────────────")
		for key, newVal := range changes {
			oldVal := existing[key]
			// Handle nested objects
			if oldMap, ok := oldVal.(map[string]interface{}); ok {
				if id, ok := oldMap["id"]; ok {
					oldVal = id
				}
			}
			// A changed tag set is shown as the IDs on each side, which is
			// how both the YAML's tags and NetBox's are compared.
			if key == "tags" {
				oldVal, newVal = c.extractTagIDs(oldVal), c.extractTagIDs(newVal)
			}

			c.logger.Warning("    │ ~ %s:", key)
			c.logger.Warning("    │   - %v", c.formatValue(oldVal))
			c.logger.Success("    │   + %v", c.formatValue(newVal))
		}
		c.logger.Debug("    └──────────────────────────────")
	}
}

// formatValue formats a value for display
func (c *NetBoxClient) formatValue(val interface{}) string {
	if val == nil {
		return "<nil>"
	}

	switch v := val.(type) {
	case string:
		return fmt.Sprintf("\"%s\"", v)
	case []interface{}:
		if len(v) == 0 {
			return "[]"
		}
		return fmt.Sprintf("[...%d items]", len(v))
	case map[string]interface{}:
		if id, ok := v["id"]; ok {
			return fmt.Sprintf("{id: %v}", id)
		}
		return "{...}"
	default:
		return fmt.Sprintf("%v", v)
	}
}

// calculateDiff compares existing object with desired state
// clearValue is the type of Clear.
type clearValue struct{}

// MarshalJSON writes Clear as null, should it reach a request body as it is.
func (clearValue) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

// Clear, as a payload value, empties the field on update: the field is sent
// as null where NetBox holds a value, and left out where it holds none. A nil
// payload value, by contrast, is never sent.
var Clear interface{} = clearValue{}

func (c *NetBoxClient) calculateDiff(existing Object, desired map[string]interface{}) map[string]interface{} {
	changes := make(map[string]interface{})

	for key, desiredValue := range desired {
		if desiredValue == nil {
			continue
		}
		if desiredValue == Clear {
			// Clear empties a field: a change only where NetBox holds a
			// value (a moved rack's location, see ReconcileRacks).
			if existingValue := existing[key]; existingValue != nil {
				changes[key] = nil
			}
			continue
		}

		existingValue, exists := existing[key]
		if !exists {
			changes[key] = desiredValue
			continue
		}

		// vid_ranges (NetBox 4.2 VLAN-group VID bounds) is a list of [min, max]
		// pairs, not a list of object references, so the ID-set comparison below
		// can't see it (every pair extracts to no ID and the field would look
		// permanently equal). Compare it as a canonical set of integer ranges,
		// tolerant of the array and "min-max" string representations NetBox may
		// return.
		if key == "vid_ranges" {
			if !vidRangesEqual(existingValue, desiredValue) {
				changes[key] = desiredValue
			}
			continue
		}

		// rear_ports (NetBox 4.5 front port terminations) is a list of
		// {position, rear_port, rear_port_position} mappings. Its entries carry
		// no "id", so the ID-set comparison below would read both sides as
		// empty and report the field permanently equal — a changed mapping
		// would never be written. Compare the mappings themselves.
		if key == "rear_ports" {
			if !portMappingsEqual(existingValue, desiredValue) {
				changes[key] = desiredValue
			}
			continue
		}

		// Slice-valued fields (e.g. tags, tagged_vlans) are compared as an
		// order-insensitive set of referenced IDs. NetBox returns them as
		// nested objects ([{id, ...}]) while we send plain []int, so a direct
		// comparison would never match and the field would be re-PATCHed on
		// every run. Treating them as ID sets keeps list fields idempotent.
		if isListField(desiredValue) || isListField(existingValue) {
			if !c.idSetEqual(existingValue, desiredValue) {
				changes[key] = desiredValue
			}
			continue
		}

		// Map-valued desired fields (currently only custom_fields) are plain
		// dictionaries of scalar values, not related-object references. NetBox
		// returns the full set of defined custom fields, so we compare the
		// desired entries as a subset: the field is changed only when a declared
		// value differs from what NetBox reports. Without this, the generic
		// nested-object handling below reduced the existing map to a scalar (0),
		// which never matched the desired map and re-PATCHed it on every run.
		if desiredMap, ok := desiredValue.(map[string]interface{}); ok {
			existingMap, _ := existingValue.(map[string]interface{})
			if !mapSubsetEqual(existingMap, desiredMap) {
				changes[key] = desiredValue
			}
			continue
		}

		// Handle nested objects. NetBox renders two different things as nested
		// objects in API responses:
		//   - related objects (site, role, device_type, ...): {"id": N, ...}
		//   - choice/enum fields (status, type, mode, face, ...):
		//     {"value": "active", "label": "Active"}
		// We send the former as a plain ID and the latter as a plain string, so
		// to stay idempotent we must reduce the existing value to the matching
		// scalar: the "id" for relations, the "value" for choice fields. The
		// previous code always extracted "id", so choice fields resolved to 0,
		// never matched the desired string, and were re-PATCHed on every run.
		if existingMap, ok := existingValue.(map[string]interface{}); ok {
			existingValue = scalarFromNetBoxObject(existingMap)
		}

		// Compare values
		if !valuesEqual(existingValue, desiredValue) {
			changes[key] = desiredValue
		}
	}

	return changes
}

// portMapping is a canonical front-port-to-rear-port termination.
type portMapping struct{ position, rearPort, rearPortPosition int }

// portMappingsEqual compares two rear_ports values as an order-insensitive set
// of terminations, tolerating the nested-object form NetBox returns for
// rear_port and the plain ID we send.
func portMappingsEqual(existing, desired interface{}) bool {
	a, b := canonicalPortMappings(existing), canonicalPortMappings(desired)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// canonicalPortMappings normalises a rear_ports value to a sorted slice.
func canonicalPortMappings(v interface{}) []portMapping {
	items, ok := v.([]interface{})
	if !ok {
		return nil
	}
	out := make([]portMapping, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		out = append(out, portMapping{
			position:         utils.GetIDFromObject(m["position"]),
			rearPort:         utils.GetIDFromObject(m["rear_port"]),
			rearPortPosition: utils.GetIDFromObject(m["rear_port_position"]),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].position != out[j].position {
			return out[i].position < out[j].position
		}
		if out[i].rearPort != out[j].rearPort {
			return out[i].rearPort < out[j].rearPort
		}
		return out[i].rearPortPosition < out[j].rearPortPosition
	})
	return out
}

// idSetEqual reports whether two slice-valued fields reference the same set of
// object IDs, ignoring order and representation (nested objects vs. plain IDs).
// It is used for list fields such as tags and tagged_vlans.
func (c *NetBoxClient) idSetEqual(existing, desired interface{}) bool {
	existingTags := c.extractTagIDs(existing)
	desiredTags := c.extractTagIDs(desired)

	if len(existingTags) != len(desiredTags) {
		return false
	}

	existingMap := make(map[int]bool)
	for _, id := range existingTags {
		existingMap[id] = true
	}

	for _, id := range desiredTags {
		if !existingMap[id] {
			return false
		}
	}

	return true
}

// extractTagIDs extracts tag IDs from various formats
func (c *NetBoxClient) extractTagIDs(tags interface{}) []int {
	var ids []int

	switch v := tags.(type) {
	case []interface{}:
		for _, tag := range v {
			if id := utils.GetIDFromObject(tag); id != 0 {
				ids = append(ids, id)
			}
		}
	case []int:
		ids = v
	}

	return ids
}

// isListField reports whether a value is a slice that must be compared as an
// ID set rather than by direct equality (a plain == on two slices either
// always reports unequal across representations or panics on identical
// uncomparable types).
func isListField(v interface{}) bool {
	switch v.(type) {
	case []interface{}, []int, []string:
		return true
	}
	return false
}

// scalarFromNetBoxObject reduces a nested NetBox object to the scalar that a
// flat desired payload is compared against. Related objects carry an "id";
// choice/enum fields instead carry a "value" (e.g. {"value": "active"}). For
// choices we compare on "value" so a string payload like "active" matches.
func scalarFromNetBoxObject(m map[string]interface{}) interface{} {
	if _, ok := m["id"]; ok {
		return utils.GetIDFromObject(m)
	}
	if v, ok := m["value"]; ok {
		return v
	}
	return utils.GetIDFromObject(m)
}

// mapSubsetEqual reports whether every entry in desired is present in existing
// with an equal value. It is used for dictionary-valued fields such as
// custom_fields, where NetBox returns every defined field but the desired
// payload only declares the subset the controller manages. A declared field
// that is absent from existing (e.g. a custom field defined after the object was
// created) counts as a difference so the value gets written.
func mapSubsetEqual(existing, desired map[string]interface{}) bool {
	for key, desiredValue := range desired {
		existingValue, ok := existing[key]
		if !ok || !valuesEqual(existingValue, desiredValue) {
			return false
		}
	}
	return true
}

// vidRangesEqual reports whether two vid_ranges values describe the same set of
// VID ranges, independent of order and representation. NetBox 4.2 may serialize
// a range either as a two-element array ([1, 4094]) or as a "min-max" string
// ("1-4094"); both reduce to the same canonical pairs here.
func vidRangesEqual(existing, desired interface{}) bool {
	a := canonicalVIDRanges(existing)
	b := canonicalVIDRanges(desired)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// canonicalVIDRanges normalizes a vid_ranges value into a sorted slice of
// [min, max] pairs. Unrecognized shapes yield an empty slice.
func canonicalVIDRanges(v interface{}) [][2]int {
	list, ok := v.([]interface{})
	if !ok {
		return nil
	}

	ranges := make([][2]int, 0, len(list))
	for _, item := range list {
		switch r := item.(type) {
		case []interface{}:
			if len(r) == 2 {
				ranges = append(ranges, [2]int{utils.GetIDFromObject(r[0]), utils.GetIDFromObject(r[1])})
			}
		case string:
			var lo, hi int
			if _, err := fmt.Sscanf(r, "%d-%d", &lo, &hi); err == nil {
				ranges = append(ranges, [2]int{lo, hi})
			}
		case map[string]interface{}:
			// Some serializers render a range as {"start": N, "end": M}.
			ranges = append(ranges, [2]int{utils.GetIDFromObject(r["start"]), utils.GetIDFromObject(r["end"])})
		}
	}

	sort.Slice(ranges, func(i, j int) bool {
		if ranges[i][0] != ranges[j][0] {
			return ranges[i][0] < ranges[j][0]
		}
		return ranges[i][1] < ranges[j][1]
	})
	return ranges
}

// valuesEqual compares two values for equality
func valuesEqual(a, b interface{}) bool {
	// Handle type conversions
	switch av := a.(type) {
	case float64:
		if bv, ok := b.(int); ok {
			return av == float64(bv)
		}
	case int:
		if bv, ok := b.(float64); ok {
			return float64(av) == bv
		}
	case string:
		if bv, ok := b.(string); ok {
			return av == bv
		}
	}

	// NetBox renders decimal fields (u_height, weight, ...) as JSON strings
	// when its serializer coerces decimals, so a numeric payload would never
	// match the string it reads back and the object would be re-PATCHed on
	// every run. Compare numerically whenever one side is a number and the
	// other is a string that cleanly parses as one; a non-numeric string
	// falls through to the plain comparison below.
	if n, s, ok := numberAndNumericString(a, b); ok {
		return n == s
	}

	return a == b
}

// numberAndNumericString reports whether a and b are a number and a numeric
// string in either order, returning both as float64.
func numberAndNumericString(a, b interface{}) (float64, float64, bool) {
	an, aNum := toFloat(a)
	bn, bNum := toFloat(b)

	as, aStr := a.(string)
	bs, bStr := b.(string)

	switch {
	case aNum && bStr:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(bs), 64)
		return an, parsed, err == nil
	case bNum && aStr:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(as), 64)
		return parsed, bn, err == nil
	}
	return 0, 0, false
}

// toFloat converts the numeric types that reach valuesEqual (JSON decoding
// yields float64; payloads may carry Go ints) to float64.
func toFloat(v interface{}) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

// Cache returns the cache manager
func (c *NetBoxClient) Cache() *CacheManager {
	return c.cache
}

// Tags returns the tag manager
func (c *NetBoxClient) Tags() *TagManager {
	return c.tagManager
}

// Recorder returns the change recorder, creating it on first use so that
// directly constructed clients (e.g. in tests) work without extra setup.
func (c *NetBoxClient) Recorder() *ChangeRecorder {
	if c.recorder == nil {
		c.recorder = NewChangeRecorder()
	}
	return c.recorder
}

// MarkSeen records an object the run reconciled by a path other than Apply
// (a cable found or created by the cable reconciler), so Prune leaves it.
func (c *NetBoxClient) MarkSeen(app, endpoint string, id int) {
	c.markSeen(app, endpoint, id)
}

// IsSeen reports whether the run has already reconciled this object.
func (c *NetBoxClient) IsSeen(app, endpoint string, id int) bool {
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	return c.seen[app+"/"+endpoint][id]
}

// EnsureManagedTag adds the managed tag to a fetched object that lacks it and
// keeps the tags it has. It is for objects the controller manages without
// declaring them one by one: NetBox creates a device's components from the
// templates of its device and module types, untagged. tagged is true when the
// tag was added, or would be in a dry run.
func (c *NetBoxClient) EnsureManagedTag(app, endpoint string, obj Object) (tagged bool, err error) {
	id := utils.GetIDFromObject(obj)
	if id == 0 || c.managedTagID == 0 || c.hasManagedTag(obj) {
		return false, nil
	}
	update := c.tagManager.InjectTag(map[string]interface{}{"tags": obj["tags"]}, c.managedTagID)
	if err := c.Update(app, endpoint, id, update); err != nil {
		return false, err
	}
	return true, nil
}

// markSeen records that the object with the given ID at app/endpoint was
// reconciled during this run, so Prune will not delete it as an orphan.
// Zero IDs (e.g. dry-run creates) are ignored.
func (c *NetBoxClient) markSeen(app, endpoint string, id int) {
	if id == 0 {
		return
	}
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	if c.seen == nil {
		c.seen = make(map[string]map[int]bool)
	}
	key := app + "/" + endpoint
	if c.seen[key] == nil {
		c.seen[key] = make(map[int]bool)
	}
	c.seen[key][id] = true
}

// seenIDs returns the set of object IDs reconciled at app/endpoint this run.
// The returned map must not be mutated; it is safe to read after the
// reconciliation phases complete, since Prune runs once no further objects
// are applied.
func (c *NetBoxClient) seenIDs(app, endpoint string) map[int]bool {
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	return c.seen[app+"/"+endpoint]
}

// MarkReconcileIncomplete records that reconciliation could not fully process
// the given endpoint this run — for example an object declared in YAML was
// skipped because a dependency was missing. Prune leaves such endpoints
// untouched: a skipped object is not marked seen and would otherwise look
// like an orphan, so pruning it would delete a declared object.
func (c *NetBoxClient) MarkReconcileIncomplete(app, endpoint string) {
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	if c.incomplete == nil {
		c.incomplete = make(map[string]bool)
	}
	c.incomplete[app+"/"+endpoint] = true
}

// reconcileIncomplete reports whether MarkReconcileIncomplete was called for
// the given endpoint this run.
func (c *NetBoxClient) reconcileIncomplete(app, endpoint string) bool {
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	return c.incomplete[app+"/"+endpoint]
}

// SetDryRun sets the dry-run mode
func (c *NetBoxClient) SetDryRun(enabled bool) {
	c.dryRun = enabled
}

// IsDryRun returns the dry-run status
func (c *NetBoxClient) IsDryRun() bool {
	return c.dryRun
}

// HasManagedTag reports whether a NetBox object carries the gitops tag.
func (c *NetBoxClient) HasManagedTag(obj Object) bool {
	return c.hasManagedTag(obj)
}

// ManagedTagID returns the managed tag ID
func (c *NetBoxClient) ManagedTagID() int {
	return c.managedTagID
}

// Logger returns the logger
func (c *NetBoxClient) Logger() *utils.Logger {
	return c.logger
}

// getObjectKeys returns a list of keys in an object for debugging
func getObjectKeys(obj Object) []string {
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	return keys
}
