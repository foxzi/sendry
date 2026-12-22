package models

import "time"

type Template struct {
	ID                    string    `json:"id"`
	Name                  string    `json:"name"`
	Description           string    `json:"description"`
	Subject               string    `json:"subject"`
	Preheader             string    `json:"preheader"` // preview line after the subject; may use variables
	HTML                  string    `json:"html"`
	Text                  string    `json:"text"`
	Variables             string    `json:"variables"` // JSON
	Folder                string    `json:"folder"`
	CurrentVersion        int       `json:"current_version"`
	UseBlocks             bool      `json:"use_blocks"`
	ContainerRadius       int       `json:"container_radius"`
	ContainerRadiusTop    int       `json:"container_radius_top"`    // overrides ContainerRadius for top corners when > 0
	ContainerRadiusBottom int       `json:"container_radius_bottom"` // overrides ContainerRadius for bottom corners when > 0
	ContainerTransparent  bool      `json:"container_transparent"`
	ContainerWidth        int       `json:"container_width"`
	ContainerPaddingV     int       `json:"container_padding_v"`
	ContainerPaddingH     int       `json:"container_padding_h"`
	PageBackground        string    `json:"page_background"` // CSS colour around the email container; empty -> "#F5F5F5"
	Sections              string    `json:"sections"`        // JSON []TemplateSection; the template's own copy of its blocks
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`

	// MCPCreatedBy is the user whose MCP token created the template ("" for
	// the panel). Only written on create; the queries do not read it.
	MCPCreatedBy string `json:"-"`
}

// TemplateSection is a part of a builder template. It is a copy of a library
// block taken when the block was added: edits of the section never touch the
// block and edits of the block never touch the template.
type TemplateSection struct {
	Name          string `json:"name"`
	SourceBlockID string `json:"source_block_id,omitempty"` // block it was copied from, informational
	HTML          string `json:"html"`
	BorderRadius  int    `json:"border_radius"`
	PaddingV      int    `json:"padding_v"`
	PaddingH      int    `json:"padding_h"`
	Background    string `json:"background"`
	GapHeight     int    `json:"gap_height"`
	GapColor      string `json:"gap_color"`
	Condition     string `json:"condition"`
}

// TemplateBlockRef is the legacy link of a template to a library block. Only
// read by the startup migration that turns links into sections.
type TemplateBlockRef struct {
	ID         int64     `json:"id"`
	TemplateID string    `json:"template_id"`
	BlockID    string    `json:"block_id"`
	Position   int       `json:"position"`
	GapHeight  int       `json:"gap_height"`
	GapColor   string    `json:"gap_color"`
	Condition  string    `json:"condition"`
	CreatedAt  time.Time `json:"created_at"`
}

type TemplateVersion struct {
	ID         int64     `json:"id"`
	TemplateID string    `json:"template_id"`
	Version    int       `json:"version"`
	Subject    string    `json:"subject"`
	Preheader  string    `json:"preheader"`
	HTML       string    `json:"html"`
	Text       string    `json:"text"`
	Variables  string    `json:"variables"`
	ChangeNote string    `json:"change_note"`
	CreatedBy  string    `json:"created_by"`
	CreatedAt  time.Time `json:"created_at"`
}

// TemplateListFilter for filtering template list
type TemplateListFilter struct {
	Search string
	Folder string
	Limit  int
	Offset int
}
