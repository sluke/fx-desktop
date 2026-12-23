package chrome

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"fx-desktop/internal/fxhome"
	"fx-desktop/internal/management"
)

type ManagementState struct {
	// The request form is the management package's; the panel renders it and
	// the app validates the same fields.
	management.Form
	Open, Busy bool
	Page       string
	// BodyScroll is the tools body's scroll offset. The page switch resets
	// it, so a shorter page does not inherit the previous page's position.
	BodyScroll *ui.ScrollState
	Output     string
	// SchemaDeprecated is filled from the last user or project schema.
	// A key marked deprecated is not written, whatever the release table says.
	SchemaDeprecated []string
	Completion       string
	Generation       uint64
	Details          []DetailSection
	Doctor           []DoctorCheck
	Credits          string
	// GeminiAPIKeySet reports only whether GEMINI_API_KEY is present in the
	// process environment. Its value is never stored, logged or displayed.
	GeminiAPIKeySet bool
	SlackLoaded     bool
	Slack           SlackStatus
	SlackProblem    string
	GitHub          GitHubState
	Models          []ModelInfo
	ModelQuery      string
	ModelsProblem   string
	// MCP reads are structured from fx's --json output, never guessed.
	MCPServers            []MCPServerInfo
	MCPDetail             *MCPServerDetail
	MCPProblem            string
	SessionView           *SessionDetail
	SessionProblem        string
	Live                  []LiveAgent
	LiveProblem           string
	ForkID, ForkWorkspace string
	SessionInstructions   string
	Profiles              []ProfileInfo
	// Allowlist edits fx's persistent local/user allow rules. The UI keeps
	// the selected scope, rule kind and tool, plus the raw rows loaded from
	// ~/.fx/settings.json.
	AllowScope    string
	AllowKind     string
	AllowDecision string
	AllowTool     string
	AllowPattern  string
	AllowRules    []AllowlistRule
	AllowProblem  string
	Skills        []SkillInfo
	SkillQuery    string
	SkillProblem  string
	// Theme state reads and applies fx's own theme via `fx theme list/show/check/set --json`.
	ThemeSupported     bool
	Supports021        bool
	ThemeRevision      uint64
	ThemeLoaded        bool
	ThemeValue         string
	ThemeShown         string
	ThemeOrigin        string
	ThemeVariable      string
	ThemeSource        string
	ThemeMode          string
	ThemeFile          string
	ThemeProblems      []string
	ThemeList          []ThemeInfo
	ThemeInput         string
	ThemeCheckSummary  string
	ThemeCheckProblems []string
	ThemeProblem       string
}

// ThemeInfo is one theme row reported by `fx theme list --json`.
type ThemeInfo struct {
	Name    string
	Source  string
	Mode    string
	About   string
	File    string
	Mod     string
	Problem string
	Current bool
}

// SkillInfo is one skill found in fx's workspace or global discovery roots.
type SkillInfo struct{ Name, Description, Source, Path string }

// AllowlistRule is one raw persistent rule from ~/.fx/settings.json.
// Category and Key are the rule exactly as fx stores it: the category name
// under "permission" and the pattern key inside it. Kind, Label and Pattern
// are how the row reads.
type AllowlistRule struct{ Scope, Kind, Category, Key, Label, Pattern, Decision string }

// AllowlistRemoveRule is the action a row's Remove button sends. It names the
// rule by its stored category and key, so any listed rule can be removed —
// the form's "remove" rebuilds a key from the kind and the typed pattern,
// which cannot name a tool rule for a path or a category this page does not
// offer.
const AllowlistRemoveRule = "remove-rule"

// RemoveRequest is the Allowlist call that removes exactly this rule.
func (r AllowlistRule) RemoveRequest() (action, scope, category, key, pattern string) {
	return AllowlistRemoveRule, r.Scope, r.Category, r.Key, ""
}

// ModelInfo is one row of the native `fx models` list.
type ModelInfo struct{ ID, Source string }

// MCPServerInfo is one row of `fx mcp list --json`.
type MCPServerInfo struct{ Name, Source, File, Transport, Status, Error string }

// MCPToolInfo is one tool reported by `fx mcp show NAME --json`.
type MCPToolInfo struct{ Name, Description string }

// MCPServerDetail is the native view of `fx mcp show NAME --json`.
type MCPServerDetail struct {
	MCPServerInfo
	Version string
	URL     string
	Command string
	Tools   []MCPToolInfo
}

// LiveAgent is one row of `fx sessions --live`. CLIRef is the read-only
// session path fx reported, including subagent segments; UIKey is the row's
// stable selection identity and is never sent to fx. A row with no verified
// CLIRef, or one whose CLIRef addresses several agents, is Ambiguous and
// cannot be queried (L5). Neither field is a delete id.
type LiveAgent struct {
	CLIRef, UIKey, Name, Title, State, Model, Profile, Workspace string
	Ambiguous                                                    bool
	Note                                                         string
	Depth                                                        int
	PID                                                          *int64
}

// ProfileInfo is one agent profile from a built-in name or a profile folder.
type ProfileInfo struct {
	Name, Source, Path, Description, Permission, Model, Effort, PromptMode string
	Tools                                                                  []string
	Ignored, RepoPermissionIgnored                                         bool
	Problem, PromptPreview                                                 string
}

// SessionDetail is the native view of `fx session --json`.
type SessionDetail struct {
	ID         string
	Created    string
	Updated    string
	Language   string
	HistoryLen int
	Turns      []SessionTurn
}

// SessionTurn is one saved turn in a session detail.
type SessionTurn struct {
	Kind      string
	User      string
	Images    int
	Assistant string
	Tools     []string
}

// DetailFact is one label/value row in the native Details page.
type DetailFact struct{ Label, Value string }

// DetailSection groups facts for one fx inspection.
type DetailSection struct {
	Title string
	Facts []DetailFact
	Text  string
}

// DoctorCheck is one `fx doctor` result.
type DoctorCheck struct{ Name, Status, Detail string }

// SlackStatus is the native rendering of `fx slack status --json`.
type SlackStatus struct {
	Installed      bool
	AppID          string
	TeamID         string
	BotUserID      string
	Expires        string
	RefreshExpires string
}

// GitHubState is the native draft/publish form for `fx pr` and `fx issue`.
type GitHubState struct {
	Kind       string
	Context    string
	Auto       bool
	Create     bool
	Output     string
	Problem    string
	Busy       bool
	Generation uint64
}

type ManagementHost struct {
	Run           func(action string)
	PickDirectory func()
	Resume        func(id, workspace string)
	// Close cancels the scans this panel started. Hiding the panel must not
	// leave a directory walk running against a generation nobody will read.
	Close func()
	// Allowlist applies one add/remove/reset to fx's settings. key is the
	// tool category or the raw rule key; pattern is the command/url/domain.
	Allowlist func(action, scope, kind, key, pattern string)
	OpenPath  func(path string)
}

// toolPageRows is the tab strip split into two rows. Eleven pages do not
// fit one row at the sheet's fixed 560 DIP width: a single row clipped the
// last pages. Two rows keep every page visible, and keep the strip's height
// constant so switching pages cannot move the sheet. All rows share one
// column grid: each tab gets the same fixed width, so the shorter row
// leaves its trailing cells empty instead of stretching over them.
var toolPageRows = [][]string{
	{"Account", "MCP", "Folders", "Details", "Sessions", "Launch"},
	{"Models", "Rules", "Skills", "Slack", "GitHub"},
}

const (
	toolTabGapX      = 2
	toolTabPaddingX  = 10
	toolTabMinColumn = 24
)

// toolPageColumnWidth divides the sheet's inner width into one grid.
// Grow(1) cannot do this: flex distributes the leftover space on top of
// each button's intrinsic width, so a row with fewer tabs ends up with
// wider columns than the row above it.
func toolPageColumnWidth(windowWidth float32) float32 {
	columns := 0
	for _, row := range toolPageRows {
		if len(row) > columns {
			columns = len(row)
		}
	}
	panelWidth := min(float32(contentMaxWidth), windowWidth-48)
	inner := panelWidth - 2*sheetBorderWidth - 2*toolTabPaddingX
	return max(float32(toolTabMinColumn), (inner-float32(columns-1)*toolTabGapX)/float32(columns))
}

const toolControlHeight = 30

var toolRadioStyle = style.Of(style.FontSize(TypeControl), style.Height(toolControlHeight), style.Align(style.Center))

func managementDialog(state *ManagementState, h ManagementHost, p Palette, onClose func()) {
	if state.BodyScroll == nil {
		state.BodyScroll = ui.NewScrollState()
	}
	c := ui.Current()
	size := c.Size()
	if state.Page == "" {
		state.Page = "Account"
	}
	selectedPage := ui.NewSignal(state.Page)
	outputSig := ui.NewSignal(state.Output)
	selectPage := func(page string) {
		state.Page = page
		selectedPage.Set(page)
		state.Output = ""
		outputSig.Set("")
		state.BodyScroll.ScrollTo(0, 0)
	}
	sheetWithClose(&state.Open, p, "Workspace tools", -1, func() {
		if h.Close != nil {
			h.Close()
		}
		if onClose != nil {
			onClose()
		}
	}, func(open *ui.Signal[bool]) {
		ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Padding(Space5, Space7), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				sheetTitle("Workspace tools", p.InkStrong)
				ui.Box().Style(style.Grow(1))

				ui.Button("Close").Style(style.FontSize(TypeControl), style.BorderWidth(0), style.Background(p.Surface), style.TextColor(p.InkMuted)).OnClick(func() {
					open.Set(false)
				})
			})
			ui.Column().Style(style.Width(style.Fill), style.Padding(Space0, toolTabPaddingX, Space4, toolTabPaddingX), style.Gap(toolTabGapX), style.NoShrink(true)).Children(func() {

				for _, row := range toolPageRows {
					ui.Row().Style(style.Width(style.Fill), style.Gap(toolTabGapX)).Children(func() {
						for _, page := range row {
							page := page

							button := ui.Button(page).Label("Tools: "+page).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.Padding(Space2, Space3), style.Width(func() float32 { return toolPageColumnWidth(size.Get().Width) }), style.NoShrink(true), style.BorderWidth(0), style.Radius(RadiusChip)).Disabled(state.Busy).OnClick(func() {
								selectPage(page)
								if page == "Models" && len(state.Models) == 0 && h.Run != nil {
									h.Run("models")
								}
								if page == "Rules" && len(state.AllowRules) == 0 && h.Run != nil {
									h.Run("allowlist-load")
								}
								if page == "Skills" && len(state.Skills) == 0 && h.Run != nil {
									h.Run("skills-load")
								}
							})
							stateSurfaceWhen(button, p, func() bool { return selectedPage.Get() == page })
							button.Style(style.TextColor(func() style.Color {
								if selectedPage.Get() == page {
									return p.Accent
								}
								return p.InkMuted
							}))
						}
					})
				}
			})
			ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Label("Workspace tool page").TrackScroll(state.BodyScroll).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Padding(Space4, Space7, Space7, Space7), style.Gap(Space5)).Children(func() {
					// statusLine is only for what fx reported or what it is
					// doing. The pages carry no standing prose: controls,
					// their labels and the badges below say what they do.
					statusLine := func(text string) {

						ui.Text(text).Style(style.FontSize(TypeControl), style.TextColor(p.InkMuted))
					}
					// badge is a short, structured fact about a setting —
					// when it takes effect — not an instruction sentence.
					badge := func(text string) {

						ui.Row().Style(style.Align(style.Center), style.Padding(InlinePadY, InlinePadX), style.Radius(RadiusChip), style.Background(p.Sunken)).Children(func() {

							mono(ui.Text(text)).Style(style.FontSize(TypeBadge), style.TextColor(p.Accent), style.SingleLine(true))
						})
					}
					// section names a group of controls. It is the design's
					// structural caption (labelText): one size for every
					// caption on the sheet, so the page reads as one form.
					section := func(text string) {
						ui.Row().Style(style.Width(style.Fill), style.Padding(Space1, Space0, Space0, Space0)).Children(func() {
							labelText(strings.ToUpper(text), p.InkFaint)
						})
					}
					field := func(label string, value *string) *ui.Signal[string] {
						input := bindFormValue(value)
						ui.Column().Style(style.Width(style.Fill), style.Gap(Space2)).Children(func() {
							labelText(label, p.InkMuted)
							ui.TextInput(input).Label(label).Style(style.FontSize(TypeInput), style.Width(style.Fill)).Disabled(state.Busy)
						})
						return input
					}
					button := func(label, action string) {
						ui.Button(label).Style(style.FontSize(TypeControl), style.Height(toolControlHeight), style.Padding(ButtonPadY, ButtonPadX)).Disabled(state.Busy || h.Run == nil).OnClick(func() {
							if !state.Busy && h.Run != nil {
								h.Run(action)
							}
						})
					}
					check := func(label string, value *bool) {
						ui.Checkbox(bindFormValue(value), label).Style(style.FontSize(TypeControl)).Disabled(state.Busy)
					}
					factRow := func(label, value string) {
						if value == "" {
							value = "—"
						}
						ui.Row().Style(style.Width(style.Fill), style.Gap(Space5)).Children(func() {

							ui.Text(label).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.Width(116))

							ui.Text(value).Style(style.FontSize(TypeControl), style.TextColor(p.Ink)).Selectable()
						})
					}
					credits := func() {
						if state.Credits != "" {
							ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(100)).Children(func() {

								ui.Text(state.Credits).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.Padding(Space4, Space5), style.Background(p.Sunken)).Selectable()
							})
						}
					}

					ui.Show(func() bool { return outputSig.Get() != "" }, func() {
						ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(150)).Label("Workspace tool output").Children(func() {

							ui.Text(outputSig.Get).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.Padding(Space4, Space5), style.Background(p.Sunken)).Selectable()
						})
					})

					ui.DynamicOn(selectedPage.Get, func(page string) {
						switch page {
						case "Account":
							section("Provider")
							ui.RadioGroup(func() {
								choiceProvider := bindFormValue(&state.Provider)
								for _, provider := range []string{"", "vercel", "google", "codex", "grok"} {
									label := provider
									if label == "" {
										label = "Choose in terminal"
									}
									// A radio list set larger than the fields
									// beside it reads as another panel.

									ui.Radio(choiceProvider, provider, label).Style(style.FontSize(TypeControl))
								}
							})
							ui.Row().Style(style.Gap(Space4)).Children(func() { button("Sign in", "login"); button("Sign out", "logout") })
							ui.Row().Style(style.Gap(Space4)).Children(func() { button("Configure Gateway key", "gateway-key"); button("Choose team", "teams") })
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("Configure Gemini key", "google-api-key")
								button("Disconnect Google Account", "google-disconnect")
							})
							if state.GeminiAPIKeySet {
								badge("GEMINI_API_KEY")
							}
							ui.Box().Style(style.Height(1))
							field("Default provider for new conversations", &state.ProviderDefault)
							ui.Row().Style(style.Gap(Space4)).Children(func() { button("Set default provider", "provider-set") })
							if state.Supports021 {
								section("AI Gateway")
								field("Base URL", &state.GatewayURL)
								field("Profile key filename (.key)", &state.KeyFile)
								ui.Row().Style(style.Gap(Space4)).Children(func() { button("Save endpoint", "gateway-endpoint"); button("Restore default", "gateway-default") })
								field("Custom provider", &state.KeyProvider)
								button("Use key file for provider", "provider-key-file")
							}
							section("Credits")
							ui.Row().Style(style.Gap(Space4)).Children(func() { button("Refresh credits", "credits") })
							credits()
						case "MCP":
							badge("Applies to new sessions")
							section("Servers")
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("List servers", "mcp-list")
								button("Check server", "mcp-show")
							})
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("Add Slack", "mcp-add-slack")
								button("Approve all project servers", "mcp-approve-all")
								button("Trust future servers", "launch-terminal")
							})
							section("Add server")
							field("Server name", &state.Name)
							choiceTransport := bindFormValue(&state.Transport)
							ui.RadioGroup(func() {

								ui.Radio(choiceTransport, "stdio", "stdio").Style(style.FontSize(TypeControl))

								ui.Radio(choiceTransport, "http", "HTTP").Style(style.FontSize(TypeControl))
							})
							ui.Show(func() bool { return choiceTransport.Get() == "http" }, func() {
								field("Server URL", &state.URL)
								ui.Column().Style(style.Width(style.Fill), style.Gap(Space1)).Children(func() {
									labelText("HTTP headers", p.InkMuted)

									ui.TextArea(bindFormValue(&state.Headers)).Placeholder("K=V, one per line").Lines(1, 3).Label("HTTP headers").Style(style.FontSize(TypeInput), style.Width(style.Fill)).Disabled(state.Busy)
								})
							}, func() {
								field("Server executable", &state.Command)
								ui.Column().Style(style.Width(style.Fill), style.Gap(Space1)).Children(func() {
									labelText("Server arguments", p.InkMuted)
									// The format belongs in the empty control,
									// not in a paragraph above it.

									ui.TextArea(bindFormValue(&state.Arguments)).Placeholder("one argument per line · spaces preserved").Lines(1, 3).Label("Server arguments").Style(style.FontSize(TypeInput), style.Width(style.Fill)).Disabled(state.Busy)
								})
								ui.Column().Style(style.Width(style.Fill), style.Gap(Space1)).Children(func() {
									labelText("Environment", p.InkMuted)

									ui.TextArea(bindFormValue(&state.Environment)).Placeholder("K=V, one per line").Lines(1, 3).Label("Environment").Style(style.FontSize(TypeInput), style.Width(style.Fill)).Disabled(state.Busy)
								})
							})
							check("Write to this project's .mcp.json", &state.MCPProject)
							check("Save without signing in", &state.MCPNoLogin)
							check("Show sign-in link in terminal", &state.MCPNoBrowser)
							ui.RadioGroup(func() {
								choiceMCPScope := bindFormValue(&state.MCPScope)

								ui.Radio(choiceMCPScope, "", "Auto scope").Style(style.FontSize(TypeControl))

								ui.Radio(choiceMCPScope, "global", "Global").Style(style.FontSize(TypeControl))

								ui.Radio(choiceMCPScope, "project", "Project").Style(style.FontSize(TypeControl))
							})
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("Add server", "mcp-add")
								button("Sign in server", "mcp-login")
								button("Sign out server", "mcp-logout")
							})
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("Remove server", "mcp-remove")
								button("Approve server", "mcp-approve")
								button("Reject server", "mcp-reject")
							})
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("Share stdio server", "mcp-share")
								button("Isolate stdio server", "mcp-isolate")
							})
							if state.MCPProblem != "" {
								statusLine(state.MCPProblem)
							}
							if len(state.MCPServers) > 0 {
								ui.Column().Style(style.Width(style.Fill), style.Gap(Space1)).Children(func() {
									labelText("Configured servers", p.InkMuted)
									ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(220)).Children(func() {
										ui.Column().Style(style.Width(style.Fill), style.Gap(Space2)).Children(func() {
											for _, server := range state.MCPServers {
												server := server

												ui.Column().Style(style.Width(style.Fill), style.Gap(Space1), style.Padding(Space3, Space4), style.Radius(RadiusChip), style.Background(p.Sunken)).Children(func() {
													ui.Row().Style(style.Width(style.Fill), style.Gap(Space3), style.Align(style.Center)).Children(func() {

														ui.Text(server.Name).Style(style.Font(MonoFont), style.FontSize(TypeControl), style.TextColor(p.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))

														ui.Text(server.Transport).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.SingleLine(true))

														ui.Text(valueOrDash(server.Status)).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(mcpStatusColor(p, server.Status)), style.SingleLine(true))
														ui.Button("Check "+server.Name).Style(style.FontSize(TypeControl), style.Padding(InlinePadY, InlinePadX)).Disabled(state.Busy || h.Run == nil).OnClick(func() {
															state.Name = server.Name
															if h.Run != nil {
																h.Run("mcp-show")
															}
														})
													})
													if server.Source != "" || server.File != "" {

														ui.Text(strings.TrimSpace(server.Source+" · "+server.File)).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.SingleLine(true))
													}
													if server.Error != "" {

														ui.Text(server.Error).Style(style.FontSize(TypeLabel), style.TextColor(p.Danger))
													}
												})
											}
										})
									})
								})
							}
							if d := state.MCPDetail; d != nil {

								ui.Column().Style(style.Width(style.Fill), style.Gap(Space2), style.Padding(Space4, Space5), style.Radius(RadiusChip), style.Background(p.Sunken)).Children(func() {

									mono(ui.Text("Checked server")).Style(style.FontSize(TypeLabel), style.TextColor(p.Accent))
									factRow("Name", d.Name)
									factRow("Status", d.Status)
									factRow("Transport", d.Transport)
									factRow("Source", d.Source)
									factRow("File", d.File)
									factRow("Version", d.Version)
									factRow("URL", d.URL)
									factRow("Command", d.Command)
									factRow("Error", d.Error)
									factRow("Tools", fmt.Sprintf("%d", len(d.Tools)))
									for _, tool := range d.Tools {
										ui.Row().Style(style.Width(style.Fill), style.Gap(Space4)).Children(func() {

											ui.Text(tool.Name).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(p.Ink), style.Width(140), style.SingleLine(true))

											ui.Text(tool.Description).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.Grow(1), style.MinWidth(0))
										})
									}
								})
							}
						case "Folders":
							badge("Applies to new sessions")
							field("Additional directory", &state.Directory)
							ui.Button("Choose directory…").Style(style.FontSize(TypeControl)).Disabled(state.Busy || h.PickDirectory == nil).OnClick(func() {
								if h.PickDirectory != nil {
									h.PickDirectory()
								}
							})
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("List directories", "workspace-list")
								button("Add directory", "workspace-add")
								button("Remove directory", "workspace-remove")
							})
							button("Clear additional directories", "workspace-clear")
						case "Details":
							section("Status")
							ui.RadioGroup(func() {
								choicePeriod := bindFormValue(&state.Period)

								ui.Radio(choicePeriod, "today", "Today").Style(style.FontSize(TypeControl))

								ui.Radio(choicePeriod, "7d", "7 days").Style(style.FontSize(TypeControl))

								ui.Radio(choicePeriod, "month", "Month").Style(style.FontSize(TypeControl))
							})
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("Refresh details", "details")
								button("Run doctor", "doctor")
								button("Refresh credits", "credits")
							})
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("Deep diagnosis", "doctor-deep")
								button("Clean old session files", "doctor-fix")
							})
							credits()
							ui.Button("Open diagnostics folder").Style(style.FontSize(TypeControl)).Disabled(h.OpenPath == nil).OnClick(func() {
								if h.OpenPath != nil {
									if root, err := fxhome.Root(); err == nil {
										h.OpenPath(filepath.Join(root, "diagnostics"))
									}
								}
							})
							ui.Button("Open last crash report").Style(style.FontSize(TypeControl)).Disabled(h.OpenPath == nil).OnClick(func() {
								if h.OpenPath != nil {
									if root, err := fxhome.Root(); err == nil {
										h.OpenPath(filepath.Join(root, "diagnostics", "last-crash.jsonl"))
									}
								}
							})
							for _, section := range state.Details {

								ui.Column().Style(style.Width(style.Fill), style.Gap(Space2), style.Padding(Space4, Space5), style.Radius(RadiusChip), style.Background(p.Sunken)).Children(func() {

									mono(ui.Text(section.Title)).Style(style.FontSize(TypeLabel), style.TextColor(p.Accent))
									for _, item := range section.Facts {
										factRow(item.Label, item.Value)
									}
									if section.Text != "" {

										ui.Text(section.Text).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(p.InkMuted)).Selectable()
									}
								})
							}
							for _, check := range state.Doctor {
								ui.Row().Style(style.Width(style.Fill), style.Gap(Space4)).Children(func() {
									label := strings.ToUpper(check.Status)
									if label == "" {
										label = "CHECK"
									}
									tone := p.InkMuted
									switch check.Status {
									case "ok":
										tone = p.OK
									case "warn":
										tone = p.Warn
									case "fail":
										tone = p.Danger
									}

									ui.Text(label).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(tone), style.Width(44))

									ui.Text(check.Name).Style(style.FontSize(TypeControl), style.TextColor(p.Ink), style.Width(100))

									ui.Text(check.Detail).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted))
								})
							}
							ui.Box().Style(style.Height(1))
							section("Release channel")
							ui.RadioGroup(func() {
								choiceChannel := bindFormValue(&state.Channel)

								ui.Radio(choiceChannel, "stable", "Stable").Style(style.FontSize(TypeControl))

								ui.Radio(choiceChannel, "dev", "Dev").Style(style.FontSize(TypeControl))
							})
							button("Upgrade on this channel", "upgrade-channel")
							section("Shell completion")
							ui.RadioGroup(func() {
								choiceCompletionShell := bindFormValue(&state.CompletionShell)

								ui.Radio(choiceCompletionShell, "bash", "Bash").Style(style.FontSize(TypeControl))

								ui.Radio(choiceCompletionShell, "zsh", "Zsh").Style(style.FontSize(TypeControl))

								ui.Radio(choiceCompletionShell, "fish", "Fish").Style(style.FontSize(TypeControl))
							})
							button("Generate completion", "completion")
							if state.Completion != "" {
								script := state.Completion

								ui.Button("Copy completion script").Style(style.FontSize(TypeControl)).OnClick(func() {
									c.Clipboard().SetText(script)
								})
							}
						case "Sessions":
							section("Saved sessions")
							button("Browse history…", "sessions")
							sessionIDInput := field("Session id", &state.SessionID)
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("Inspect session", "session-inspect")
								button("Recover corrupt session", "session-recover")
								button("Fork session", "session-fork")
							})
							if state.ForkID != "" {
								id, workspace := state.ForkID, state.ForkWorkspace
								ui.Button("Open fork").Style(style.FontSize(TypeControl)).Disabled(state.Busy || h.Resume == nil).OnClick(func() {
									if !state.Busy && h.Resume != nil {
										h.Resume(id, workspace)
									}
								})
							}
							field("Tail turns", &state.Tail)
							check("Include other workspaces", &state.LiveAll)
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("Show live sessions", "sessions-live")
								button("Read session tail", "session-tail")
								button("Refresh profiles", "profiles")
							})
							if state.LiveProblem != "" {
								statusLine(state.LiveProblem)
							}
							for _, agent := range state.Live {
								agent := agent
								label := strings.Repeat("  ", agent.Depth)
								if agent.Name != "" {
									label += agent.Name
								} else if agent.Title != "" {
									label += agent.Title
								} else {
									label += agent.CLIRef
								}
								stateName := agent.State
								if stateName == "" {
									stateName = "未提供"
								}
								if agent.PID != nil {
									stateName += fmt.Sprintf(" · PID %d", *agent.PID)
								}
								if agent.Ambiguous {
									stateName += " · " + agent.Note
								}
								ui.Row().Style(style.Width(style.Fill), style.Gap(Space3), style.Align(style.Center)).Children(func() {

									ui.Text(label).Style(style.FontSize(TypeControl), style.TextColor(p.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))

									ui.Text(stateName).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.SingleLine(true))
									ui.Button("Select").Label("Select "+agent.UIKey).Style(style.FontSize(TypeControl), style.Padding(InlinePadY, InlinePadX)).Disabled(agent.CLIRef == "" || agent.Ambiguous).OnClick(func() {
										// A disabled control must not dispatch either:
										// the check here is the behaviour, not only
										// the greyed-out look.
										if agent.CLIRef == "" || agent.Ambiguous {
											return
										}
										state.SessionID = agent.CLIRef
										sessionIDInput.Set(agent.CLIRef)
									})
								})
							}
							for _, profile := range state.Profiles {

								ui.Column().Style(style.Width(style.Fill), style.Gap(Space1), style.Padding(Space3, Space4), style.Radius(RadiusChip), style.Background(p.Sunken)).Children(func() {

									ui.Text(profile.Name+" · "+profile.Source).Style(style.FontSize(TypeControl), style.TextColor(p.Ink), style.SingleLine(true))
									if profile.Description != "" {

										ui.Text(profile.Description).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted))
									}
									if profile.RepoPermissionIgnored {

										ui.Text("Workspace profiles cannot set a permission mode.").Style(style.FontSize(TypeLabel), style.TextColor(p.Warn))
									} else if profile.Permission != "" {

										ui.Text("Permission "+profile.Permission).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.SingleLine(true))
									}
									if profile.Problem != "" {

										ui.Text(profile.Problem).Style(style.FontSize(TypeLabel), style.TextColor(p.Danger))
									}
								})
							}
							ui.Box().Style(style.Height(1))
							section("Conversion")
							button("Convert old sessions", "sessions-convert")
							if state.SessionProblem != "" {
								statusLine(state.SessionProblem)
							}
							if d := state.SessionView; d != nil {

								ui.Column().Style(style.Width(style.Fill), style.Gap(Space2), style.Padding(Space4, Space5), style.Radius(RadiusChip), style.Background(p.Sunken)).Children(func() {

									mono(ui.Text("Session detail")).Style(style.FontSize(TypeLabel), style.TextColor(p.Accent))
									factRow("ID", d.ID)
									factRow("Created", d.Created)
									factRow("Updated", d.Updated)
									factRow("Turns", fmt.Sprintf("%d", d.HistoryLen))
									factRow("Language", d.Language)
								})
								if len(d.Turns) > 0 {
									ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(260)).Children(func() {
										ui.Column().Style(style.Width(style.Fill), style.Gap(Space2)).Children(func() {
											for i, turn := range d.Turns {
												turn := turn

												ui.Column().Style(style.Width(style.Fill), style.Gap(Space1), style.Padding(Space3, Space4), style.Radius(RadiusChip), style.Background(p.Sunken)).Children(func() {
													label := fmt.Sprintf("%d · %s", i+1, valueOrDash(turn.Kind))
													if turn.Images > 0 {
														label += fmt.Sprintf(" · %d image(s)", turn.Images)
													}
													labelText(label, p.InkMuted)
													if turn.User != "" {

														ui.Text("You: "+turn.User).Style(style.FontSize(TypeLabel), style.TextColor(p.Ink))
													}
													if turn.Assistant != "" {

														ui.Text(turn.Assistant).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted))
													}
													if len(turn.Tools) > 0 {

														ui.Text("Tools: "+strings.Join(turn.Tools, ", ")).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(p.InkMuted))
													}
												})
											}
										})
									})
								}
							}
						case "Models":
							filter := field("Filter models", &state.ModelQuery)
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("Refresh models", "models")
								ui.Button("Clear filter").Style(style.FontSize(TypeControl), style.Padding(ButtonPadY, ButtonPadX)).Disabled(state.Busy || h.Run == nil).OnClick(func() {
									if !state.Busy && h.Run != nil {
										filter.Set("")
										h.Run("models-clear")
									}
								})
							})
							if state.ModelsProblem != "" {
								statusLine(state.ModelsProblem)
							}
							ui.DynamicOn(filter.Get, func(value string) {
								query := strings.ToLower(strings.TrimSpace(value))
								matched := make([]ModelInfo, 0, len(state.Models))
								for _, model := range state.Models {
									if query != "" && !strings.Contains(strings.ToLower(model.ID), query) && !strings.Contains(strings.ToLower(model.Source), query) {
										continue
									}
									matched = append(matched, model)
								}
								if len(matched) == 0 {
									ui.Text("No models match the filter.").Style(style.FontSize(TypeControl), style.TextColor(p.InkMuted))
								} else {
									ui.List(func() []ModelInfo { return matched }, func(m ModelInfo) string { return m.ID + "\x00" + m.Source }, func(model ModelInfo, _ ui.ListRow) {
										ui.ButtonBase().Style(style.Width(style.Fill), style.Padding(Space2, Space3), style.Radius(RadiusChip)).Label("Use model " + model.ID).OnClick(func() {
											state.Model = model.ID
											selectPage("Launch")
										}).Children(func() {
											ui.Text(model.ID).Style(style.Font(MonoFont), style.FontSize(TypeControl), style.TextColor(p.Ink), style.SingleLine(true))
											ui.Box().Style(style.Grow(1))
											ui.Text(model.Source).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.SingleLine(true))
										})
									}).Style(style.Width(style.Fill), style.MaxHeight(280), style.Gap(Space1)).Label("Available models")
								}
								ui.Textf("%d shown", len(matched)).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted))
							})
						case "Launch":
							badge("Applies to new sessions")
							button("Start new conversation", "launch")
							section("Overrides")
							field("Provider override", &state.ProviderOverride)
							field("Model override", &state.Model)
							if state.Supports021 {
								labelText("Tool placement", p.InkMuted)
								ui.TextArea(bindFormValue(&state.ToolPlacement)).Placeholder("read_file=always  shell=on_demand").Lines(1, 3).Label("Tool placement").Style(style.Width(style.Fill), style.FontSize(TypeInput)).Disabled(state.Busy)
							}
							ui.Column().Style(style.Width(style.Fill), style.Gap(Space2)).Children(func() {
								labelText("Reasoning effort", p.InkMuted)

								ui.TextInput(bindFormValue(&state.Effort)).Placeholder("auto · minimal · low · medium · high · xhigh").Label("Reasoning effort").Style(style.FontSize(TypeInput), style.Width(style.Fill)).Disabled(state.Busy)
							})
							ui.Column().Style(style.Width(style.Fill), style.Gap(Space1)).Children(func() {
								labelText("Additional directories", p.InkMuted)

								ui.TextArea(bindFormValue(&state.AddDirs)).Placeholder("one absolute path per line").Lines(1, 3).Label("Additional directories").Style(style.FontSize(TypeInput), style.Width(style.Fill)).Disabled(state.Busy)
							})
							ui.Column().Style(style.Width(style.Fill), style.Gap(Space1)).Children(func() {
								labelText("Context limit overrides", p.InkMuted)

								ui.TextArea(bindFormValue(&state.ContextLimits)).Placeholder("NAME=BYTES|off, one per line").Lines(1, 3).Label("Context limit overrides").Style(style.FontSize(TypeInput), style.Width(style.Fill)).Disabled(state.Busy)
							})
							ui.Column().Style(style.Width(style.Fill), style.Gap(Space1)).Children(func() {
								labelText("Fast mode", p.InkMuted)
								ui.RadioGroup(func() {
									choiceFast := bindFormValue(&state.Fast)

									ui.Radio(choiceFast, "default", "Default").Style(toolRadioStyle)

									ui.Radio(choiceFast, "on", "On").Style(toolRadioStyle)

									ui.Radio(choiceFast, "off", "Off").Style(toolRadioStyle)
								})
							})
							ui.Column().Style(style.Width(style.Fill), style.Gap(Space1)).Children(func() {
								labelText("Ultra mode", p.InkMuted)
								ui.RadioGroup(func() {
									choiceUltra := bindFormValue(&state.Ultra)

									ui.Radio(choiceUltra, "default", "Default").Style(toolRadioStyle)

									ui.Radio(choiceUltra, "on", "On").Style(toolRadioStyle)

									ui.Radio(choiceUltra, "off", "Off").Style(toolRadioStyle)
								})
							})
							check("Do not load additional directories", &state.NoAdditionalDirs)
							field("ACP log path", &state.LogPath)
							ui.Column().Style(style.Width(style.Fill), style.Gap(Space1)).Children(func() {
								labelText("Append session instructions", p.InkMuted)

								ui.TextArea(bindFormValue(&state.SessionInstructions)).Lines(1, 3).Label("Append session instructions").Style(style.FontSize(TypeInput), style.Width(style.Fill)).Disabled(state.Busy)
							})
							button("Start with these options", "launch")
							section("Interactive fx")
							field("Agent profile", &state.Profile)
							field("Instances", &state.Instances)
							button("Open fx terminal", "launch-terminal")
						case "Rules":
							// The file is a location, not an explanation: naming it
							// beside the scope controls is enough.
							labelText(fxSettingsLabel(), p.InkMuted).Style(style.SingleLine(true))
							badge("Applies to new sessions")
							ui.RadioGroup(func() {
								choiceAllowScope := bindFormValue(&state.AllowScope)

								ui.Radio(choiceAllowScope, "local", "This workspace").Style(style.FontSize(TypeControl))

								ui.Radio(choiceAllowScope, "user", "All workspaces").Style(style.FontSize(TypeControl))
							})
							choiceAllowKind := bindFormValue(&state.AllowKind)
							ui.RadioGroup(func() {

								ui.Radio(choiceAllowKind, "tool", "Tool").Style(style.FontSize(TypeControl))

								ui.Radio(choiceAllowKind, "command", "Command").Style(style.FontSize(TypeControl))

								ui.Radio(choiceAllowKind, "url", "URL").Style(style.FontSize(TypeControl))

								ui.Radio(choiceAllowKind, "domain", "Web fetch domain").Style(style.FontSize(TypeControl))
							})
							ui.Show(func() bool { return choiceAllowKind.Get() == "tool" }, func() {
								ui.RadioGroup(func() {
									choiceAllowTool := bindFormValue(&state.AllowTool)
									for _, tool := range []struct{ key, label string }{
										{"read", "Read files"}, {"edit", "Edit files"},
										{"glob", "Glob files"}, {"grep", "Grep files"}, {"skill", "Skills"},
										{"subagent", "Subagents"}, {"web_fetch", "Web fetch"}, {"*", "All tools"},
									} {

										ui.Radio(choiceAllowTool, tool.key, tool.label).Style(style.FontSize(TypeControl))
									}
								})
							}, func() {
								field("Command, URL or domain", &state.AllowPattern)
							})
							allow := func(action string) {
								if state.Busy || h.Allowlist == nil {
									return
								}
								h.Allowlist(action, state.AllowScope, state.AllowKind, state.AllowTool, state.AllowPattern)
							}
							ui.RadioGroup(func() {
								choiceAllowDecision := bindFormValue(&state.AllowDecision)

								ui.Radio(choiceAllowDecision, "", "Allow").Style(style.FontSize(TypeControl))

								ui.Radio(choiceAllowDecision, "ask", "Ask").Style(style.FontSize(TypeControl))

								ui.Radio(choiceAllowDecision, "deny", "Deny").Style(style.FontSize(TypeControl))
							})
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								ui.Button("Add rule").Style(style.FontSize(TypeControl), style.Padding(ButtonPadY, ButtonPadX)).Disabled(state.Busy || h.Allowlist == nil).OnClick(func() {
									action := "add"
									if state.AllowDecision == "ask" || state.AllowDecision == "deny" {
										action += "-" + state.AllowDecision
									}
									allow(action)
								})
								ui.Button("Remove selected").Style(style.FontSize(TypeControl), style.Padding(ButtonPadY, ButtonPadX)).Disabled(state.Busy || h.Allowlist == nil).OnClick(func() { allow("remove") })
							})
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								ui.Button("Reset this kind").Style(style.FontSize(TypeControl), style.Padding(ButtonPadY, ButtonPadX)).Disabled(state.Busy || h.Allowlist == nil).OnClick(func() { allow("reset") })
								ui.Button("Reset scope").Style(style.FontSize(TypeControl), style.Padding(ButtonPadY, ButtonPadX)).Disabled(state.Busy || h.Allowlist == nil).OnClick(func() { allow("reset-all") })
							})
							if state.AllowProblem != "" {
								statusLine(state.AllowProblem)
							}
							if len(state.AllowRules) == 0 {
								statusLine("No rules")
							} else {
								ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(220)).Children(func() {
									ui.Column().Style(style.Width(style.Fill), style.Gap(Space1)).Children(func() {
										for _, rule := range state.AllowRules {
											rule := rule
											ui.Row().Style(style.Width(style.Fill), style.Gap(Space4), style.Align(style.Center)).Children(func() {
												scope := "Global"
												if rule.Scope == "local" {
													scope = "Workspace"
												}

												ui.Text(scope).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.Width(64))

												ui.Text(rule.Label).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.Width(120))

												ui.Text(rule.Pattern).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(p.Ink), style.Grow(1), style.MinWidth(0))

												ui.Text(rule.Decision).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.SingleLine(true))
												ui.Button("Remove").Style(style.FontSize(TypeControl), style.Padding(InlinePadY, InlinePadX)).Disabled(state.Busy || h.Allowlist == nil).OnClick(func() {
													if h.Allowlist != nil {
														h.Allowlist(rule.RemoveRequest())
													}
												})
											})
										}
									})
								})
							}
							section("Preferences")
							field("Key", &state.ConfigKey)
							field("Value", &state.ConfigValue)
							ui.RadioGroup(func() {
								choiceConfigScope := bindFormValue(&state.ConfigScope)

								ui.Radio(choiceConfigScope, "", "All sources").Style(style.FontSize(TypeControl))

								ui.Radio(choiceConfigScope, "global", "Global settings").Style(style.FontSize(TypeControl))

								ui.Radio(choiceConfigScope, "workspace", "Workspace settings").Style(style.FontSize(TypeControl))
							})
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("List settings", "config-list")
								button("Read setting", "config-get")
								button("Save setting", "config-set")
								button("Remove setting", "config-unset")
							})
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("User schema", "config-schema")
								button("Project schema", "config-schema-project")
								button("Migrate legacy display settings", "settings-migrate")
							})
							if state.Supports021 {
								section("Tool placement")
								field("Built-in tool", &state.PlacementTool)
								ui.Row().Style(style.Gap(Space4)).Children(func() {
									button("Always", "placement-always")
									button("On demand", "placement-on_demand")
									button("Default", "placement-default")
								})
							}
							if state.ThemeSupported {
								section("fx theme")
								ui.Row().Style(style.Gap(Space4)).Children(func() {
									button("Refresh themes", "theme-refresh")
									if state.Supports021 {
										button("Preview in terminal", "theme-preview")
									}
								})
								if state.ThemeLoaded {
									ui.Column().Style(style.Width(style.Fill), style.Gap(Space2), style.Padding(Space4, Space5), style.Radius(RadiusChip), style.Background(p.Sunken)).Children(func() {
										mono(ui.Text("Active fx theme")).Style(style.FontSize(TypeLabel), style.TextColor(p.Accent))
										factRow("Shown", state.ThemeShown)
										factRow("Value", state.ThemeValue)
										factRow("Origin", state.ThemeOrigin)
										factRow("Source", state.ThemeSource)
										factRow("Mode", state.ThemeMode)
										factRow("File", state.ThemeFile)
										if state.ThemeVariable != "" {
											factRow("Override", state.ThemeVariable)
										}
										for _, prob := range state.ThemeProblems {
											ui.Text(prob).Style(style.FontSize(TypeLabel), style.TextColor(p.Warn))
										}
									})
								}
								if len(state.ThemeList) > 0 {
									ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(220)).Children(func() {
										ui.Column().Style(style.Width(style.Fill), style.Gap(Space2)).Children(func() {
											for _, theme := range state.ThemeList {
												theme := theme
												ui.Column().Style(style.Width(style.Fill), style.Gap(Space1), style.Padding(Space3, Space4), style.Radius(RadiusChip), style.Background(p.Sunken)).Children(func() {
													ui.Row().Style(style.Width(style.Fill), style.Gap(Space3), style.Align(style.Center)).Children(func() {
														name := theme.Name
														if theme.Current {
															name += " · active"
														}
														ui.Text(name).Style(style.Font(MonoFont), style.FontSize(TypeControl), style.TextColor(p.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
														ui.Text(theme.Source).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.SingleLine(true))
														ui.Text(theme.Mode).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.SingleLine(true))
														ui.Button("Use").Label("Use theme "+theme.Name).Style(style.FontSize(TypeControl), style.Padding(InlinePadY, InlinePadX)).Disabled(state.Busy || h.Run == nil).OnClick(func() {
															if !state.Busy && h.Run != nil {
																state.ThemeInput = theme.Name
																h.Run("theme-set")
															}
														})
													})
													if theme.About != "" {
														ui.Text(theme.About).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted))
													}
													if theme.File != "" {
														ui.Text(theme.File).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.SingleLine(true))
													}
													if theme.Problem != "" {
														ui.Text(theme.Problem).Style(style.FontSize(TypeLabel), style.TextColor(p.Warn))
													}
												})
											}
										})
									})
								}
								field("Theme name or file", &state.ThemeInput)
								ui.Row().Style(style.Gap(Space4)).Children(func() {
									button("Apply theme", "theme-set")
									button("Check theme", "theme-check")
								})
								if state.ThemeCheckSummary != "" {
									ui.Text(state.ThemeCheckSummary).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted))
								}
								for _, prob := range state.ThemeCheckProblems {
									ui.Text(prob).Style(style.FontSize(TypeLabel), style.TextColor(p.Warn))
								}
								if state.ThemeProblem != "" {
									ui.Text(state.ThemeProblem).Style(style.FontSize(TypeLabel), style.TextColor(p.Danger))
								}
							}
							section("Experimental workspace capture")
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("Enable capture", "capture-on")
								button("Disable capture", "capture-off")
							})
						case "Skills":
							skillFilter := field("Filter skills", &state.SkillQuery)
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("Refresh skills", "skills-load")
								ui.Button("Open workspace skills").Style(style.FontSize(TypeControl)).Disabled(state.Busy || h.OpenPath == nil || state.Project == "").OnClick(func() {
									if h.OpenPath != nil {
										h.OpenPath(filepath.Join(state.Project, ".fx", "skills"))
									}
								})
							})
							if state.SkillProblem != "" {
								statusLine(state.SkillProblem)
							}
							ui.DynamicOn(skillFilter.Get, func(value string) {
								terms := strings.Fields(strings.ToLower(strings.TrimSpace(value)))
								type indexedSkill struct {
									idx   int
									skill SkillInfo
								}
								matched := make([]indexedSkill, 0, len(state.Skills))
								for i, skill := range state.Skills {
									if !skillMatchesTerms(skill, terms) {
										continue
									}
									matched = append(matched, indexedSkill{idx: i, skill: skill})
								}
								if len(matched) == 0 {
									ui.Text("No skills match the filter.").Style(style.FontSize(TypeControl), style.TextColor(p.InkMuted))
								} else {
									ui.List(func() []indexedSkill { return matched }, func(s indexedSkill) int { return s.idx }, func(item indexedSkill, _ ui.ListRow) {
										skill := item.skill
										ui.Column().Style(style.Width(style.Fill), style.Gap(Space1), style.Padding(Space3, Space4), style.Radius(RadiusChip), style.Background(p.Sunken)).Children(func() {
											ui.Row().Style(style.Width(style.Fill), style.Gap(Space3), style.Align(style.Center)).Children(func() {
												ui.Text(skill.Name).Style(style.FontSize(TypeControl), style.TextColor(p.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
												ui.Text(skill.Source).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.SingleLine(true))
												ui.Button("Open").Style(style.FontSize(TypeControl), style.Padding(InlinePadY, InlinePadX)).Disabled(h.OpenPath == nil).OnClick(func() {
													if h.OpenPath != nil {
														h.OpenPath(skill.Path)
													}
												})
											})
											if skill.Description != "" {
												ui.Text(skill.Description).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted))
											}
										})
									}).Style(style.Width(style.Fill), style.MaxHeight(280), style.Gap(Space3)).Label("Available skills")
								}
								ui.Textf("%d shown", len(matched)).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted))
							})
						case "Slack":
							ui.Row().Style(style.Gap(Space4)).Children(func() {
								button("Refresh status", "slack-status")
								button("Install workspace bot", "slack-install")
								button("Refresh tokens", "slack-refresh")
							})
							button("Add Slack MCP server", "mcp-add-slack")
							if state.SlackProblem != "" {
								statusLine(state.SlackProblem)
							}
							if !state.SlackLoaded {
								break
							}

							ui.Column().Style(style.Width(style.Fill), style.Gap(Space2), style.Padding(Space4, Space5), style.Radius(RadiusChip), style.Background(p.Sunken)).Children(func() {
								status := "Not installed"
								if state.Slack.Installed {
									status = "Installed"
								}
								factRow("State", status)
								factRow("App id", state.Slack.AppID)
								factRow("Team id", state.Slack.TeamID)
								factRow("Bot user id", state.Slack.BotUserID)
								factRow("Access expires", state.Slack.Expires)
								factRow("Refresh expires", state.Slack.RefreshExpires)
							})
						case "GitHub":
							ui.RadioGroup(func() {
								choiceKind := bindFormValue(&state.GitHub.Kind)

								ui.Radio(choiceKind, "pr", "Pull request").Style(style.FontSize(TypeControl))

								ui.Radio(choiceKind, "issue", "Issue").Style(style.FontSize(TypeControl))
							})

							ui.TextArea(bindFormValue(&state.GitHub.Context)).Lines(2, 5).Label("Context (optional)").Style(style.FontSize(TypeInput), style.Width(style.Fill)).Disabled(state.Busy || state.GitHub.Busy)
							ui.Column().Style(style.Width(style.Fill), style.Gap(Space1)).Children(func() {

								ui.Checkbox(bindFormValue(&state.GitHub.Auto), "Let fx review permissions automatically").Style(style.FontSize(TypeControl)).Disabled(state.Busy || state.GitHub.Busy)

								ui.Checkbox(bindFormValue(&state.GitHub.Create), "Publish with GitHub").Style(style.FontSize(TypeControl)).Disabled(state.Busy || state.GitHub.Busy)
							})
							ui.Button("Run GitHub action").Style(style.FontSize(TypeControl), style.Padding(ButtonPadY, ButtonPadX)).Disabled(state.Busy || state.GitHub.Busy || h.Run == nil).OnClick(func() {
								if !state.Busy && !state.GitHub.Busy && h.Run != nil {
									h.Run("github-run")
								}
							})
							if state.GitHub.Busy {
								statusLine("Running fx…")
							}
							if state.GitHub.Problem != "" {
								statusLine(state.GitHub.Problem)
							}
							if state.GitHub.Output != "" {
								ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(180)).Label("GitHub action output").Children(func() {

									ui.Text(state.GitHub.Output).Style(style.Font(MonoFont), style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.Padding(Space4, Space5), style.Background(p.Sunken)).Selectable()
								})
							}
						}
						if state.Busy {
							statusLine("Reading fx…")
						}
					})
				})
			})
		})
	})
}

func fxSettingsLabel() string {
	root, err := fxhome.Root()
	if err != nil {
		return "fx settings.json"
	}
	return filepath.Join(root, "settings.json")
}

func valueOrDash(value string) string {
	if strings.TrimSpace(value) == "" {
		return "—"
	}
	return value
}

// mcpStatusColor keeps color semantic: failures are danger, servers waiting
// on a connection are warn, healthy servers are OK, and unknown states stay
// muted rather than inventing a tone.
func mcpStatusColor(p Palette, status string) style.Color {
	s := strings.ToLower(strings.TrimSpace(status))
	switch {
	case s == "ready" || s == "connected" || s == "ok" || s == "running":
		return p.OK
	case strings.Contains(s, "error") || s == "failed":
		return p.Danger
	case s == "retrying" || s == "starting" || s == "connecting" || strings.Contains(s, "approval"):
		return p.Warn
	default:
		return p.InkMuted
	}
}

func skillMatches(skill SkillInfo, query string) bool {
	if query == "" {
		return true
	}
	return skillMatchesTerms(skill, strings.Fields(strings.ToLower(query)))
}

func skillMatchesTerms(skill SkillInfo, terms []string) bool {
	if len(terms) == 0 {
		return true
	}
	name := strings.ToLower(skill.Name)
	desc := strings.ToLower(skill.Description)
	for _, word := range terms {
		if !strings.Contains(name, word) && !strings.Contains(desc, word) {
			return false
		}
	}
	return true
}
