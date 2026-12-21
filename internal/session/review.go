package session

import (
	json "encoding/json/v2"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/worksonmyai/kontora/internal/githubrepo"
	"github.com/worksonmyai/kontora/internal/runoutput"
)

const (
	ReviewStagingFileEnvVar = "KONTORA_REVIEW_STAGING_FILE"
	maxReviewManifestBytes  = 32 << 10
)

// ReviewStage names files to capture at completion, not a workflow result.
type ReviewStage struct {
	Markdown string             `json:"markdown"`
	Images   []string           `json:"images,omitempty"`
	External *ReviewExternalRef `json:"external,omitempty"`
}

// ReviewExternalRef is an optional agent claim, not a verified delivery output.
type ReviewExternalRef struct {
	Repo string `json:"repo"`
	PR   int64  `json:"pr"`
}

func (s ReviewStage) outputs() (*runoutput.Outputs, error) {
	if s.Markdown == "" {
		return nil, fmt.Errorf("--markdown is required")
	}
	if len(s.Images) > MaxReviewImages {
		return nil, fmt.Errorf("review accepts at most %d PNG images", MaxReviewImages)
	}
	if ref := s.External; ref != nil && (!githubrepo.ValidSlug(ref.Repo) || ref.PR <= 0) {
		return nil, fmt.Errorf("review reference requires --repo owner/repo and a positive --pr number")
	}
	out := &runoutput.Outputs{Documents: []runoutput.Document{{Title: "Review", Path: s.Markdown, Kind: "review"}}}
	for i, image := range s.Images {
		out.Artifacts = append(out.Artifacts, runoutput.Artifact{Name: fmt.Sprintf("Screenshot %d", i+1), Path: image, MediaType: "image/png"})
	}
	if err := validateOutputFields(out); err != nil {
		return nil, err
	}
	return out, nil
}

// Write atomically submits one manifest to the launch's fresh destination.
func (s ReviewStage) Write(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%s must name an absolute staging file for this launch", ReviewStagingFileEnvVar)
	}
	if _, err := s.outputs(); err != nil {
		return err
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if len(data) > maxReviewManifestBytes {
		return fmt.Errorf("review manifest exceeds %d bytes", maxReviewManifestBytes)
	}
	return linkResult(path, data)
}

// ReadReviewStage returns only the paths for CaptureOutputs. Missing stages
// return an error matching os.ErrNotExist.
func ReadReviewStage(path string) (*runoutput.Outputs, error) {
	out, _, err := ReadReviewStageWithRef(path)
	return out, err
}

// ReadReviewStageWithRef reads the paths and optional external reference from
// the same manifest. The reference never populates Outputs.PullRequest.
func ReadReviewStageWithRef(path string) (*runoutput.Outputs, *ReviewExternalRef, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("review manifest is not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxReviewManifestBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if len(data) > maxReviewManifestBytes {
		return nil, nil, fmt.Errorf("review manifest exceeds %d bytes", maxReviewManifestBytes)
	}
	var s ReviewStage
	if err := json.Unmarshal(data, &s, json.RejectUnknownMembers(true)); err != nil {
		return nil, nil, err
	}
	out, err := s.outputs()
	if err != nil {
		return nil, nil, err
	}
	return out, s.External, nil
}
