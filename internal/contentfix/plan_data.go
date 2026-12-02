package contentfix

// Copy shared with the seed defaults (internal/content/site_content_seed.go).
// A test in the content package keeps the two in sync.
const (
	NewHomeFeature3Description = "Cloud processing runs in isolated jobs. File retention varies by tool; see Privacy & Security for details."
	NewSubscribeSecurityTitle  = "How we handle your files"
	NewSubscribeSecurityTags   = "Secure transfers,Many tools run in your browser,Cleanup of temporary files,Retention varies by tool"
	NewSubscribeFAQFilesStored = "It depends on the tool. Many tools run in your browser by default and do not upload your file. For cloud processing, file retention varies by tool. Studio session files and exports can remain after processing (exports for up to 24 hours), and cleanup may be delayed."
	NewAboutSecurityDesc       = "Your files remain yours. Cloud file retention varies by tool. Studio session files and exports can remain after processing; cleanup may be delayed. We design Platen PDF around simplicity, security, and performance without unnecessary complexity."
	NewAboutStat               = `{"value":"7","label":"Tool Categories"}`

	// FileRetentionSummary is FILE_RETENTION_COPY.summary from the frontend.
	FileRetentionSummary = "Cloud file retention varies by tool. Studio session files and exports can remain after processing; cleanup may be delayed."
)

const (
	oldHomeFeature3Description = "Secure processing sandboxes compile your document jobs and clear data after completion."
	oldSubscribeSecurityTitle  = "Your files stay completely private"
	oldSubscribeSecurityTags   = "Temporary processing,Secure transfers,Automatic cleanup,No permanent storage"
	oldSubscribeFAQFilesStored = "No. Files are processed temporarily in ephemeral sandboxes and automatically deleted after processing."
	oldAboutSecurityDesc       = "Your files remain yours. Documents are processed securely, used only for the requested operation, and automatically removed after processing. We design Platen PDF around simplicity, security, and performance without unnecessary complexity."
	oldAboutStat               = `{"value":"100%","label":"Privacy First"}`
)

func tool(slug, col, oldText, newText string) TextRule {
	return TextRule{Table: ToolsTable, Key: slug, Column: col, Old: []string{oldText}, New: newText}
}

// Badges for the V2 tools (plan section 2).
var badgeRules = []BadgeRule{
	{"/highlight-pdf-v2", "Scanned PDFs"},
	{"/underline-pdf-v2", "Scanned PDFs"},
	{"/strikeout-pdf-v2", "Scanned PDFs"},
	{"/pdf-to-markdown-v2", "Scanned PDFs"},
	{"/searchable-pdf-v2", "Scanned PDFs"},
	{"/document-extraction-v2", "Scanned PDFs"},
	{"/ocr-text-v2", "OCR"},
}

// DefaultSpec is the full correction set from the live copy update plan.
func DefaultSpec() Spec {
	var text []TextRule
	text = append(text, generatedDescriptionRules...)
	text = append(text, generatedV2Rules...)

	// Table 2: SEO / FAQ strings (full old text known from the last bundled value).
	text = append(text,
		tool("/compress-pdf", "faq_json",
			"Yes, you can upload and significantly reduce the size of large PDF documents securely right in your browser.",
			"Yes, you can upload and significantly reduce the size of large PDF documents. Compression runs in your browser by default; large or aggressive compression may use cloud processing."),
		tool("/edit-pdf", "seo_description",
			"Edit text, add shapes, insert images, and modify your PDF directly in your browser.",
			"Edit text, add shapes, insert images, and modify your PDF. Edits are compiled on our servers."),
		tool("/sign-pdf", "faq_json",
			"Yes, your document is processed securely in the browser, allowing you to add signatures safely without permanently storing your files.",
			"Signing runs in your browser by default, so your document is not uploaded unless you choose Cloud mode or a cloud fallback is used. Cloud retention details apply in that case."),
		tool("/studio-v2", "faq_json",
			"Yes, our advanced PDF processing canvas and all of its integrated features are completely free to use directly in your browser.",
			"Yes, our advanced PDF processing canvas and its integrated features are free to use. Some features may use cloud processing."),
		// Plan proposes adding a browser-side AES claim that it marks unverified;
		// only the backend-verified sentence is published here.
		tool("/lock-pdf", "faq_json",
			"We utilize robust, industry-standard AES encryption to ensure your document remains completely secure.",
			"Cloud processing encrypts your PDF with AES-128."),
		tool("/merge-pdf", "faq_json",
			"Yes, our PDF merging tool is completely free to use online.",
			"Yes, our PDF merging tool is free to use online."),
	)

	// Table 3: site content (snapshot text and, where it differs, the seed text).
	about := func(col string, olds []string, nw string) TextRule {
		return TextRule{Table: AboutTable, Column: col, Old: olds, New: nw}
	}
	text = append(text,
		about("hero_title", []string{"Built for Performance, Security, and Local-First Reliability"},
			"Built for Performance, Security, and Reliability"),
		about("hero_description", []string{"Platen PDF delivers high-performance client-side document processing with seamless offline capabilities and secure cloud execution."},
			"Platen PDF delivers high-performance document processing. Many tools run in your browser, and some run on our servers."),
		about("highlights_json", []string{"Standard operations execute 100% locally in your browser using WASM."},
			"Many standard operations run in your browser using WASM. Cloud processing is used for conversion and OCR tools, and when you choose it or Auto falls back."),
		about("highlights_json", []string{"Zero document telemetry. Files are never stored permanently."}, FileRetentionSummary),
		about("security_description", []string{oldAboutSecurityDesc}, NewAboutSecurityDesc),
		TextRule{Table: HomeTable, Column: "feature3_description", Old: []string{oldHomeFeature3Description}, New: NewHomeFeature3Description},
		TextRule{Table: SubscribeTable, Column: "security_title", Old: []string{oldSubscribeSecurityTitle}, New: NewSubscribeSecurityTitle},
		TextRule{Table: SubscribeTable, Column: "security_tags", Old: []string{oldSubscribeSecurityTags}, New: NewSubscribeSecurityTags},
		TextRule{Table: SubscribeTable, Column: "faqs_json", Old: []string{oldSubscribeFAQFilesStored}, New: NewSubscribeFAQFilesStored},
	)

	return Spec{
		Text: text,
		// Table 2 rows where the plan quotes only part of the old text.
		Phrases: []PhraseRule{
			{ToolsTable, "/crop-pdf", "seo_description", " securely in your browser.", ". Runs in your browser by default."},
			{ToolsTable, "/studio-v2", "seo_description", " completely manage", " manage"},
			{ToolsTable, "/unlock-pdf", "faq_json", "completely intact", "intact"},
			{ToolsTable, "/markdown-to-pdf", "faq_json", "completely and accurately renders", "accurately renders"},
		},
		Elements: []ElementRule{{Table: AboutTable, Column: "stats_json", Old: oldAboutStat, New: NewAboutStat}},
		Global: []Phrase{
			{"directly in your browser", "online"},
			{"entirely editable", "image-based"},
			{"never stored permanently", "retained for a period that varies by tool"},
			{"100% Privacy First", "How we handle your files"},
			{"automatically removed after processing", "retained for a period that varies by tool"},
		},
	}
}

// Icons and badges exposed for the runner.
func IconRules() []IconRule   { return generatedIconRules }
func BadgeRules() []BadgeRule { return badgeRules }
