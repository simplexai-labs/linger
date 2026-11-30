package library

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/imagepicker"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/mobile"
	"github.com/oldwinter/linger/mobile/internal/api"
	"github.com/oldwinter/linger/mobile/internal/components"
	"github.com/oldwinter/linger/mobile/internal/i18n"
	"github.com/oldwinter/linger/mobile/internal/layout"
	"github.com/oldwinter/linger/mobile/internal/theme"
)

func (s *Screen) viewDocsSegment(c *ui.Context) {
	t := c.Theme()

	s.mu.Lock()
	myTree := s.myTree
	sharedTree := s.sharedTree
	allDocs := append([]api.Document(nil), s.documents...)
	roomDocs := append([]api.Document(nil), s.roomDocs...)
	rooms := append([]api.RoomListItem(nil), s.rooms...)
	if s.docRoomID == "" && len(rooms) > 0 {
		s.docRoomID = rooms[0].ID
	}
	selectedDocRoomID := s.docRoomID
	s.mu.Unlock()

	ui.Scroll(c).FillWidth().Grow(1).Basis(0).TrackScroll(&s.scroll[SegmentDocs]).Children(func() {
		layout.ReadableWrap(c, layout.Of(c).ReadableMaxWidth, func() {
			ui.Column(c).FillWidth().Padding(12, 16, 24, 16).Gap(10).Children(func() {
				// Tree switcher (My Docs / Shared / Room Docs)
				components.SegmentedControl(c, &s.docTreeTab,
					i18n.T("library.docs.view_my"),
					i18n.T("library.docs.view_shared"),
					i18n.T("library.docs.view_room"))

				// Action bar: New Note, Upload File, Upload Photo
				ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
					newBtn := components.CompactPrimaryButton(c, i18n.T("library.docs.new_note_short"), nil, false)
					if newBtn.Clicked() {
						s.newNoteTitle = ""
						s.newNoteErr = ""
						s.newNoteSheetOpen = true
					}
					upFileBtn := components.CompactSecondaryButton(c, i18n.T("library.docs.upload_file"), nil, s.uploadBusy)
					if upFileBtn.Clicked() {
						s.triggerUploadFile()
					}
					upPhotoBtn := components.CompactSecondaryButton(c, i18n.T("library.docs.upload_photo"), nil, s.uploadBusy)
					if upPhotoBtn.Clicked() {
						s.triggerUploadPhoto()
					}
				})

				if s.uploadErr != "" {
					components.StatusBanner(c, components.ToneDanger, s.uploadErr, i18n.T("common.dismiss"), func() {
						s.uploadErr = ""
					})
				}

				if s.docTreeTab == 2 && len(rooms) > 0 {
					ui.ScrollHorizontal(c).FillWidth().Children(func() {
						ui.Row(c).Gap(6).Children(func() {
							for _, rm := range rooms {
								rm := rm
								on := selectedDocRoomID == rm.ID
								bg := theme.Extra(t).MutedBg
								fg := t.TextMuted
								if on {
									bg = t.Accent
									fg = t.AccentText
								}
								chip := ui.Row(c.Key(rm.ID)).MinHeight(theme.TouchTarget).PaddingX(12).Radius(999).Background(bg).
									AlignItems(ui.Center).Shrink(0).Role(ui.RoleTab).Label(i18n.Tf("library.docs.room_chip_a11y", map[string]any{"name": rm.Name})).Checked(on)
								chip.Children(func() {
									ui.Text(c, rm.Name).FontSize(12).FontWeight(600).TextColor(fg).NoWrap()
								})
								if chip.Clicked() {
									s.mu.Lock()
									s.docRoomID = rm.ID
									s.mu.Unlock()
									selectedDocRoomID = rm.ID
									s.fetchRoomDocsAsync(rm.ID)
								}
							}
						})
					})
				}

				if s.docTreeTab < 2 && s.docFolderID != "" {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
						backBtn := components.SecondaryTouchButton(c, i18n.T("library.docs.up_folder"), false)
						if backBtn.Clicked() {
							s.popDocFolder()
						}
						if len(s.docFolderTrail) > 0 {
							ui.Text(c, strings.Join(s.docFolderTrail, " / ")).FontSize(12).TextColor(t.TextMuted).MaxLines(1)
						}
					})
				}

				switch s.docTreeTab {
				case 0:
					s.renderTreeNodes(c, myTree.Items, allDocs)
				case 1:
					s.renderTreeNodes(c, sharedTree.Items, nil)
				case 2:
					s.renderDocumentSlice(c, roomDocs, i18n.T("library.docs.room_empty"))
				}
			})
		})
	})
}

func (s *Screen) renderTreeNodes(c *ui.Context, nodes []api.DocumentTreeNode, fallbackDocs []api.Document) {
	t := c.Theme()
	var folders []api.DocumentTreeNode
	var docs []api.Document

	for _, n := range nodes {
		parent := ""
		if n.ParentID != nil {
			parent = *n.ParentID
		}
		if parent != s.docFolderID {
			continue
		}
		if n.NodeKind == "folder" {
			folders = append(folders, n)
		} else if n.Document != nil {
			docs = append(docs, *n.Document)
		}
	}

	// Fall back to flat library documents when no folder tree was returned (e.g. offline cache).
	if len(nodes) == 0 && len(fallbackDocs) > 0 && s.docFolderID == "" {
		docs = fallbackDocs
	}

	if len(folders) == 0 && len(docs) == 0 {
		components.EmptyState(c, theme.IconLibrary, i18n.T("library.docs.empty_title"),
			i18n.T("library.docs.empty_body"),
			i18n.T("library.docs.create_note"), func() {
				s.newNoteSheetOpen = true
			})
		return
	}

	if len(folders) > 0 {
		ex := theme.Extra(t)
		components.GroupedCard(c, func() {
			for idx, f := range folders {
				f := f
				if idx > 0 {
					components.InsetDivider(c, 52)
				}
				row := ui.Row(c.Key("folder:"+f.ID)).FillWidth().MinHeight(54).Padding(10, 14).Gap(10).
					Background(t.Surface).AlignItems(ui.Center).
					Role(ui.RoleButton).Label(i18n.Tf("library.docs.folder_a11y", map[string]any{"name": f.Name}))
				if row.Pressed() {
					row.Background(t.SurfacePressed)
				}
				row.Children(func() {
					ui.Row(c).Size(32, 32).Radius(9).Background(ex.BrandTint).AlignItems(ui.Center).Justify(ui.Center).Shrink(0).Children(func() {
						theme.IconBox(c, 16, ex.BrandText, theme.IconLibrary)
					})
					ui.Text(c, f.Name).FontSize(14.5).FontWeight(600).TextColor(t.Text).Grow(1).Basis(0).MaxLines(1)
					theme.IconBox(c, 16, ex.TextSubtle, theme.IconChevronRight)
				})
				if row.Clicked() {
					s.docFolderID = f.ID
					s.docFolderTrail = append(s.docFolderTrail, f.Name)
				}
			}
		})
	}

	s.renderDocumentSlice(c, docs, "")
}

func (s *Screen) popDocFolder() {
	s.docFolderID = ""
	if len(s.docFolderTrail) > 0 {
		s.docFolderTrail = s.docFolderTrail[:len(s.docFolderTrail)-1]
	}
	s.mu.Lock()
	items := append([]api.DocumentTreeNode(nil), s.myTree.Items...)
	if s.docTreeTab == 1 {
		items = append([]api.DocumentTreeNode(nil), s.sharedTree.Items...)
	}
	s.mu.Unlock()
	if len(s.docFolderTrail) > 0 {
		wantName := s.docFolderTrail[len(s.docFolderTrail)-1]
		for _, n := range items {
			if n.NodeKind == "folder" && n.Name == wantName {
				s.docFolderID = n.ID
				break
			}
		}
	}
}

func (s *Screen) renderDocumentSlice(c *ui.Context, docs []api.Document, emptyMsg string) {
	t := c.Theme()
	if len(docs) == 0 {
		if emptyMsg != "" {
			components.EmptyState(c, theme.IconLibrary, i18n.T("library.docs.empty_title"), emptyMsg, "", nil)
		}
		return
	}
	components.GroupedCard(c, func() {
		for idx, doc := range docs {
			doc := doc
			if idx > 0 {
				components.InsetDivider(c, 62)
			}
			row := ui.Row(c.Key("doc:"+doc.ID)).FillWidth().MinHeight(62).Padding(11, 14).Gap(12).
				Background(t.Surface).AlignItems(ui.Center).
				Role(ui.RoleButton).Label(i18n.Tf("library.docs.doc_a11y", map[string]any{"name": doc.Title}))
			if row.Pressed() {
				row.Background(t.SurfacePressed)
			}
			row.Children(func() {
				components.AvatarBadge(c, doc.Title, 36)
				ui.Column(c).Grow(1).Basis(0).Gap(3).Children(func() {
					ui.Text(c, doc.Title).FontSize(14.5).FontWeight(600).LetterSpacing(-0.1).TextColor(t.Text).MaxLines(1)
					ui.Text(c, i18n.DocKindLabel(doc.Format)+" \u00b7 "+i18n.FormatDateTimeUTC(doc.UpdatedAt)).FontSize(11.5).TextColor(t.TextMuted).MaxLines(1)
				})
				components.StatusPill(c, i18n.DocKindLabel(doc.RepresentationFormat), components.ToneNeutral)
			})
			if row.Clicked() {
				s.openDocument(doc)
			}
		}
	})
}

func (s *Screen) fetchRoomDocsAsync(roomID string) {
	client := s.client()
	if client == nil {
		return
	}
	go func() {
		if dp, err := client.ListRoomDocuments(context.Background(), roomID, 50, ""); err == nil {
			s.mu.Lock()
			s.roomDocs = dp.Items
			s.mu.Unlock()
			s.notify()
		}
	}()
}

// OpenDocumentForTest opens the Document Reader directly for docID.
func (s *Screen) OpenDocumentForTest(docID string) {
	s.enqueueUI(func() {
		s.openDocumentByID(docID)
	})
}

func (s *Screen) openDocumentByID(docID string) {
	s.mu.Lock()
	var found *api.Document
	for i := range s.documents {
		if s.documents[i].ID == docID {
			cp := s.documents[i]
			found = &cp
			break
		}
	}
	s.mu.Unlock()
	if found != nil {
		s.openDocument(*found)
		return
	}
	s.openDocument(api.Document{ID: docID, Title: i18n.T("library.docs.document_fallback")})
}

func (s *Screen) openDocument(doc api.Document) {
	cp := doc
	s.readerDoc = &cp
	s.readerOpen = true
	s.readerBusy = true
	s.commentsSheetOpen = false
	s.versionsSheetOpen = false
	s.renameSheetOpen = false
	s.deleteConfirmOpen = false
	s.closeHTMLPreview()
	s.readerErr = ""
	s.readerNotice = ""
	s.readerBytes = nil
	s.readerText = ""
	s.readerImgSrc = nil
	s.readerCodeState = nil
	s.readerVersions = nil
	s.readerHistory = nil
	s.readerThreads = nil
	s.readerImgZoom.Reset()

	client := s.client()
	if client == nil {
		s.readerBusy = false
		s.readerErr = i18n.T("library.docs.offline_body_err")
		return
	}

	go func() {
		ctx := context.Background()
		latest, gErr := client.GetDocument(ctx, doc.ID)
		data, ct, dErr := client.DownloadLatestDocument(ctx, doc.ID)
		vers, _ := client.ListDocumentVersions(ctx, doc.ID)
		hist, _ := client.ListDocumentHistory(ctx, doc.ID, 20)
		threads, _ := client.ListDocumentCommentThreads(ctx, doc.ID)

		var imgSrc ui.ImageSource
		var codeSt *editor.State
		var textBody string

		resolvedDoc := doc
		if gErr == nil {
			resolvedDoc = latest
		}
		if dErr == nil {
			if isImageDoc(resolvedDoc, ct) {
				if decoded, decErr := ui.DecodeImage(data); decErr == nil {
					imgSrc = decoded
				}
			} else if isCodeDoc(resolvedDoc, ct) {
				textBody = string(data)
				buf := editor.NewBuffer(textBody)
				if lang := editor.LanguageFor(resolvedDoc.Title); lang != nil {
					buf.SetLanguage(lang)
				}
				codeSt = &editor.State{
					Buffer:     buf,
					ReadOnly:   true,
					FitContent: true,
					SoftWrap:   true,
				}
			} else if utf8.Valid(data) {
				textBody = string(data)
			}
		}

		s.enqueueUI(func() {
			s.readerBusy = false
			if gErr == nil {
				d := latest
				s.readerDoc = &d
			}
			if dErr != nil {
				s.readerErr = api.PresentError(dErr)
			} else {
				s.readerErr = ""
				s.readerBytes = data
				s.readerContentType = ct
				s.readerText = textBody
				s.readerImgSrc = imgSrc
				s.readerCodeState = codeSt
			}
			s.readerVersions = vers
			s.readerHistory = hist.Items
			s.readerThreads = threads
		})
	}()
}

func (s *Screen) viewDocumentReaderSheet(c *ui.Context) {
	t := c.Theme()
	mobile.Sheet(c, &s.readerOpen, mobile.SheetOptions{
		Detents: []float32{0.88, 0.98},
		Label:   i18n.T("library.docs.reader_title"),
	}, func() {
		doc := s.readerDoc
		if doc == nil {
			return
		}
		ui.Scroll(c).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(c).FillWidth().Padding(12, 16, 28, 16).Gap(12).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
					ui.Column(c).Grow(1).Basis(0).Gap(2).Children(func() {
						ui.Text(c, doc.Title).FontSize(18).Bold().TextColor(t.Text)
						ui.Text(c, i18n.DocKindLabel(doc.Format)+" \u00b7 "+i18n.DocKindLabel(doc.RepresentationFormat)).FontSize(12).TextColor(t.TextMuted)
					})
					components.StatusPill(c, i18n.DocStatusLabel(doc.Status), components.ToneInfo)
				})

				if s.readerErr != "" {
					components.StatusBanner(c, components.ToneDanger, s.readerErr, i18n.T("common.retry"), func() {
						s.openDocument(*doc)
					})
				}
				if s.readerNotice != "" {
					components.StatusBanner(c, components.ToneSuccess, s.readerNotice, i18n.T("common.ok"), func() {
						s.readerNotice = ""
					})
				}

				// Reader toolbar
				ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
					vBtn := components.SecondaryTouchButton(c, i18n.Tf("library.docs.versions_btn", map[string]any{"count": len(s.readerVersions) + len(s.readerHistory)}), false)
					if vBtn.Clicked() {
						s.versionsSheetOpen = true
					}
					cBtn := components.SecondaryTouchButton(c, i18n.Tf("library.docs.comments_btn", map[string]any{"count": len(s.readerThreads)}), false)
					if cBtn.Clicked() {
						s.commentsSheetOpen = true
					}
					dlBtn := components.SecondaryTouchButton(c, i18n.T("library.docs.save_copy"), len(s.readerBytes) == 0)
					if dlBtn.Clicked() {
						s.saveReaderCopy(*doc)
					}
					renBtn := components.SecondaryTouchButton(c, i18n.T("library.docs.rename"), false)
					if renBtn.Clicked() {
						s.renameDraft = doc.Title
						s.renameSheetOpen = true
					}
					if isHTMLDoc(*doc, s.readerContentType) && len(s.readerVersions) > 0 {
						htmlBtn := components.PrimaryTouchButton(c, i18n.T("library.docs.open_html"), false)
						if htmlBtn.Clicked() {
							s.openHTMLPreview(s.readerVersions[0].ID)
						}
					}
					delBtn := components.DangerTouchButton(c, i18n.T("common.delete"), false)
					if delBtn.Clicked() {
						s.deleteConfirmOpen = true
					}
				})

				ui.Divider(c)

				if s.readerBusy {
					components.LoadingSkeleton(c, 3)
					return
				}

				// Native content dispatch
				switch {
				case s.readerImgSrc != nil:
					mobile.Zoomable(c, &s.readerImgZoom, mobile.ZoomOptions{Min: 1, Max: 4, DoubleTap: 2}, func() {
						ui.Image(c, s.readerImgSrc).FillWidth().Height(260)
					}).FillWidth().Height(260)
				case s.readerCodeState != nil:
					editor.View(c, s.readerCodeState).FillWidth().MinHeight(200)
				case s.readerText != "":
					markdown.View(c, s.readerText, &s.mdOpts).FillWidth()
				case len(s.readerBytes) > 0:
					ui.Text(c, i18n.Tf("library.docs.binary_info", map[string]any{"bytes": len(s.readerBytes)})).
						FontSize(13).TextColor(t.TextMuted)
				}
			})
		})
	})
}

func canonicalOriginTuple(u *url.URL) (string, string, bool) {
	if u == nil || u.Scheme == "" || u.Host == "" {
		return "", "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", "", false
	}
	port := u.Port()
	if port == "" {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	return scheme, host + ":" + port, true
}

// validateDocPreviewURL ensures a signed document preview URL uses an allowed
// scheme and matches the connected Linger host origin (blocking file://,
// javascript:, data:, linger://, and arbitrary external origins).
func validateDocPreviewURL(previewURL, hostBaseURL string, allowPlainHTTP bool) error {
	raw := strings.TrimSpace(previewURL)
	if raw == "" {
		return errors.New(i18n.T("library.docs.preview_err.empty"))
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New(i18n.Tf("library.docs.preview_err.invalid", map[string]any{"err": err.Error()}))
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "https":
	case "http":
		if !allowPlainHTTP {
			return errors.New(i18n.T("library.docs.preview_err.plain_http"))
		}
	default:
		return errors.New(i18n.Tf("library.docs.preview_err.scheme", map[string]any{"scheme": u.Scheme}))
	}
	s1, h1, ok1 := canonicalOriginTuple(u)
	if !ok1 {
		return errors.New(i18n.T("library.docs.preview_err.missing_host"))
	}
	if strings.TrimSpace(hostBaseURL) != "" {
		base, bErr := url.Parse(strings.TrimSpace(hostBaseURL))
		if bErr != nil {
			return errors.New(i18n.T("library.docs.preview_err.invalid_host"))
		}
		s2, h2, ok2 := canonicalOriginTuple(base)
		if !ok2 || s1 != s2 || h1 != h2 {
			return errors.New(i18n.T("library.docs.preview_err.origin_mismatch"))
		}
	}
	return nil
}

func allowDocPreviewNavigation(navURL, initialURL, hostBaseURL string, allowPlainHTTP bool) bool {
	u := strings.TrimSpace(navURL)
	if strings.EqualFold(u, "about:blank") {
		return true
	}
	if err := validateDocPreviewURL(u, hostBaseURL, allowPlainHTTP); err != nil {
		return false
	}
	if initialURL != "" {
		initParsed, err1 := url.Parse(initialURL)
		navParsed, err2 := url.Parse(u)
		if err1 != nil || err2 != nil {
			return false
		}
		s1, h1, ok1 := canonicalOriginTuple(initParsed)
		s2, h2, ok2 := canonicalOriginTuple(navParsed)
		return ok1 && ok2 && s1 == s2 && h1 == h2
	}
	return true
}

func (s *Screen) closeHTMLPreview() {
	s.htmlPreviewOpen = false
	s.mu.Lock()
	s.htmlPreviewGen++
	s.mu.Unlock()
	s.destroyPreviewWebView()
}

func (s *Screen) openHTMLPreview(versionID string) {
	client := s.client()
	if client == nil {
		return
	}
	hostBase := client.BaseURL()
	allowPlain := client.AllowPlainHTTP()
	s.htmlPreviewOpen = true
	s.htmlPreviewURL = ""
	s.htmlPreviewErr = ""
	s.mu.Lock()
	s.htmlPreviewGen++
	gen := s.htmlPreviewGen
	s.mu.Unlock()
	go func() {
		sess, err := client.CreateDocumentPreviewSession(context.Background(), versionID)
		var (
			resolvedURL string
			inlineHTML  string
			useInline   bool
			preErr      string
		)
		if err != nil {
			preErr = api.PresentError(err)
		} else {
			resolvedURL = client.ResolveEndpointURL(sess.PreviewURL)
			if vErr := validateDocPreviewURL(resolvedURL, hostBase, allowPlain); vErr != nil {
				preErr = i18n.Tf("library.docs.blocked_preview", map[string]any{"err": vErr.Error()})
			} else if client.TLSFingerprint() != "" {
				// System WebViews reject Desktop Companion's self-signed SPKI-pinned TLS certificate
				// (NSURLErrorServerCertificateUntrusted -1202 on iOS). Fetch the preview HTML via our
				// SPKI-pinned HTTP client and load it directly into an untrusted sandboxed WebView.
				useInline = true
				if u, uErr := url.Parse(resolvedURL); uErr != nil {
					preErr = uErr.Error()
				} else if raw, _, fErr := client.DoBytes(context.Background(), http.MethodGet, u.RequestURI(), nil, nil); fErr != nil {
					preErr = api.PresentError(fErr)
				} else {
					inlineHTML = string(raw)
				}
			}
		}
		s.enqueueUI(func() {
			s.mu.Lock()
			stale := s.closed || s.htmlPreviewGen != gen
			win := s.deps.Window
			createWV := s.previewWebViewFactory
			s.mu.Unlock()
			if !s.htmlPreviewOpen || stale {
				return
			}
			if preErr != "" {
				s.htmlPreviewErr = preErr
				return
			}
			s.htmlPreviewURL = resolvedURL
			if createWV == nil && win != nil {
				createWV = win.NewWebView
			}
			if createWV != nil {
				s.destroyPreviewWebView()
				opts := mygo.WebViewOptions{
					Page: mygo.PageOptions{
						Untrusted: true,
					},
				}
				if !useInline {
					opts.URL = resolvedURL
				}
				if wv, wErr := createWV(opts); wErr == nil {
					if wv != nil {
						wv.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
							if useInline {
								if u := strings.TrimSpace(e.URL); u != "" && !strings.EqualFold(u, "about:blank") {
									e.PreventDefault()
								}
								return
							}
							if !allowDocPreviewNavigation(e.URL, resolvedURL, hostBase, allowPlain) {
								e.PreventDefault()
							}
						})
						if useInline {
							wv.Page().LoadHTML(inlineHTML, "")
						}
					}
					s.htmlWebView = wv
				} else {
					s.htmlPreviewErr = wErr.Error()
				}
			}
		})
	}()
}

func (s *Screen) destroyPreviewWebView() {
	if s.htmlWebView != nil {
		s.htmlWebView.Destroy()
		s.htmlWebView = nil
	}
}

func (s *Screen) viewHTMLPreviewSheet(c *ui.Context) {
	t := c.Theme()
	wasOpen := s.htmlPreviewOpen
	mobile.Sheet(c, &s.htmlPreviewOpen, mobile.SheetOptions{
		Detents: []float32{0.92, 0.98},
		Label:   i18n.T("library.docs.html_preview_a11y"),
	}, func() {
		ui.Column(c).Fill().Padding(12, 16, 20, 16).Gap(10).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Text(c, i18n.T("library.docs.html_preview_title")).FontSize(16).Bold().TextColor(t.Text)
				closeBtn := components.SecondaryTouchButton(c, i18n.T("common.close"), false)
				if closeBtn.Clicked() {
					s.closeHTMLPreview()
				}
			})
			if s.htmlPreviewErr != "" {
				components.StatusBanner(c, components.ToneDanger, s.htmlPreviewErr, "", nil)
			}
			if s.htmlPreviewURL != "" {
				ui.Text(c, i18n.Tf("library.docs.signed_url", map[string]any{"url": s.htmlPreviewURL})).FontSize(11).TextColor(t.TextMuted).MaxLines(2)
			}
			if s.htmlWebView != nil {
				ui.WebView(c, s.htmlWebView).FillWidth().Grow(1).Basis(0)
			} else if s.htmlPreviewURL != "" && s.htmlPreviewErr == "" {
				components.StatusBanner(c, components.ToneInfo,
					i18n.T("library.docs.webview_hint"), "", nil)
			}
		})
	})
	if wasOpen && !s.htmlPreviewOpen {
		s.closeHTMLPreview()
	}
}

func (s *Screen) viewVersionsSheet(c *ui.Context) {
	t := c.Theme()
	mobile.Sheet(c, &s.versionsSheetOpen, mobile.SheetOptions{
		Detents: []float32{0.68, 0.90},
		Label:   i18n.T("library.docs.versions_a11y"),
	}, func() {
		doc := s.readerDoc
		if doc == nil {
			return
		}
		ui.Scroll(c).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(c).FillWidth().Padding(12, 16, 24, 16).Gap(10).Children(func() {
				ui.Text(c, i18n.T("library.docs.versions_title")).FontSize(18).Bold().TextColor(t.Text)
				for _, v := range s.readerVersions {
					v := v
					ui.Row(c.Key(v.ID)).FillWidth().Padding(10, 10).Radius(10).Background(t.Surface).Border(1, t.Border).
						AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
						ui.Column(c).Grow(1).Basis(0).Gap(2).Children(func() {
							ui.Text(c, i18n.Tf("library.docs.version_row", map[string]any{"num": v.VersionNumber, "name": v.Filename})).FontSize(13).FontWeight(600).TextColor(t.Text)
							ui.Text(c, i18n.Tf("library.docs.version_meta", map[string]any{"source": i18n.DocVersionSourceLabel(v.Source), "bytes": v.SizeBytes})).FontSize(11).TextColor(t.TextMuted)
						})
						dl := components.SecondaryTouchButton(c, i18n.T("library.docs.load_btn"), false)
						if dl.Clicked() {
							s.loadVersionContent(v.ID, v.Filename, v.MediaType)
						}
					})
				}
				if len(s.readerHistory) > 0 {
					ui.Text(c, i18n.T("library.docs.history_title")).FontSize(14).FontWeight(600).TextColor(t.Text)
					for _, h := range s.readerHistory {
						h := h
						ui.Row(c.Key(h.ID)).FillWidth().Padding(10, 10).Radius(10).Background(t.Surface).Border(1, t.Border).
							AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
							ui.Column(c).Grow(1).Basis(0).Gap(2).Children(func() {
								ui.Text(c, i18n.Tf("library.docs.history_row", map[string]any{"seq": h.PersistedSeq, "kind": i18n.DocHistoryTriggerLabel(h.Trigger)})).FontSize(13).FontWeight(600).TextColor(t.Text)
								ui.Text(c, h.CreatedBy.DisplayName).FontSize(11).TextColor(t.TextMuted)
							})
							rst := components.SecondaryTouchButton(c, i18n.T("library.docs.restore_btn"), false)
							if rst.Clicked() {
								s.restoreHistoryAsync(doc.ID, h.ID)
							}
						})
					}
				}
			})
		})
	})
}

func (s *Screen) loadVersionContent(verID, filename, mediaType string) {
	client := s.client()
	if client == nil {
		return
	}
	go func() {
		data, ct, err := client.DownloadDocumentVersion(context.Background(), verID)
		s.enqueueUI(func() {
			if err != nil {
				s.readerErr = api.PresentError(err)
				return
			}
			s.readerBytes = data
			s.readerContentType = ct
			if utf8.Valid(data) {
				s.readerText = string(data)
			}
			s.versionsSheetOpen = false
			s.readerNotice = i18n.Tf("library.docs.toast.loaded_version", map[string]any{"name": filename})
			_ = mediaType
		})
	}()
}

func (s *Screen) restoreHistoryAsync(docID, historyID string) {
	client := s.client()
	if client == nil {
		return
	}
	go func() {
		err := client.RestoreDocumentHistoryEntry(context.Background(), docID, historyID)
		s.enqueueUI(func() {
			if err != nil {
				s.readerErr = api.PresentError(err)
				return
			}
			s.versionsSheetOpen = false
			if s.readerDoc != nil {
				s.openDocument(*s.readerDoc)
			}
			s.readerNotice = i18n.T("library.docs.toast.restored_checkpoint")
		})
	}()
}

func (s *Screen) viewDocCommentsSheet(c *ui.Context) {
	t := c.Theme()
	mobile.Sheet(c, &s.commentsSheetOpen, mobile.SheetOptions{
		Detents: []float32{0.75, 0.94},
		Label:   i18n.T("library.docs.comments_a11y"),
	}, func() {
		doc := s.readerDoc
		if doc == nil {
			return
		}
		ui.Scroll(c).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(c).FillWidth().Padding(12, 16, 24, 16).Gap(10).Children(func() {
				ui.Text(c, i18n.T("library.docs.comments_title")).FontSize(18).Bold().TextColor(t.Text)

				for _, th := range s.readerThreads {
					th := th
					ui.Column(c.Key(th.ID)).FillWidth().Padding(10, 10).Radius(10).Background(theme.Extra(t).MutedBg).Gap(6).Children(func() {
						ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
							status := i18n.WorkStateLabel("open")
							tone := components.ToneInfo
							if th.Resolved {
								status = i18n.WorkStateLabel("resolved")
								tone = components.ToneSuccess
							}
							components.StatusPill(c, status, tone)
							btnLbl := i18n.T("library.docs.resolve_btn")
							if th.Resolved {
								btnLbl = i18n.T("library.docs.reopen_btn")
							}
							resBtn := components.SecondaryTouchButton(c, btnLbl, false)
							resBtn.MinHeight(theme.TouchTarget).Padding(4, 10)
							if resBtn.Clicked() {
								s.resolveDocThreadAsync(th.ID, !th.Resolved)
							}
						})
						for _, cm := range th.Comments {
							ui.Text(c, cm.Author.DisplayName+": "+cm.Body).FontSize(13).TextColor(t.Text)
						}
						if s.replyThreadID == th.ID {
							ui.TextArea(c, &s.replyInput).FillWidth().MinHeight(56).Placeholder(i18n.T("library.docs.reply_placeholder")).Label(i18n.T("library.docs.reply_a11y"))
							ui.Row(c).FillWidth().Gap(6).Children(func() {
								sendR := components.PrimaryTouchButton(c, i18n.T("library.docs.reply_btn"), strings.TrimSpace(s.replyInput) == "")
								sendR.Grow(1).Basis(0)
								if sendR.Clicked() {
									s.replyDocThreadAsync(th.ID, s.replyInput)
								}
								cancR := components.SecondaryTouchButton(c, i18n.T("common.cancel"), false)
								if cancR.Clicked() {
									s.replyThreadID = ""
								}
							})
						} else {
							rb := components.SecondaryTouchButton(c, i18n.T("library.docs.reply_btn"), false)
							rb.MinHeight(theme.TouchTarget)
							if rb.Clicked() {
								s.replyThreadID = th.ID
								s.replyInput = ""
							}
						}
					})
				}

				ta := ui.TextArea(c, &s.commentInput).FillWidth().MinHeight(68).
					Placeholder(i18n.T("library.docs.new_comment_placeholder")).Label(i18n.T("library.docs.new_comment_a11y"))
				// Snapshot IME composing state during build; ui.Element handles expire before OnTextKey runs.
				composing := ta.Composing()
				ta.OnTextKey(func(k ui.TextKey) bool {
					if k.Key != ui.KeyEnter || composing || k.Mods != 0 {
						return false
					}
					txt := strings.TrimSpace(k.Text())
					if txt == "" {
						return true
					}
					k.SetText("")
					s.commentInput = ""
					s.createDocThreadAsync(doc.ID, txt)
					return true
				})
				addBtn := components.PrimaryTouchButton(c, i18n.T("library.docs.post_comment"), strings.TrimSpace(s.commentInput) == "")
				addBtn.FillWidth()
				if addBtn.Clicked() {
					s.createDocThreadAsync(doc.ID, s.commentInput)
				}
			})
		})
	})
}

func (s *Screen) createDocThreadAsync(docID, body string) {
	client := s.client()
	body = strings.TrimSpace(body)
	if client == nil || body == "" {
		return
	}
	go func() {
		th, err := client.CreateDocumentCommentThread(context.Background(), docID, body)
		s.enqueueUI(func() {
			if err != nil {
				s.readerErr = api.PresentError(err)
				if strings.TrimSpace(s.commentInput) == "" {
					s.commentInput = body
				}
				return
			}
			if strings.TrimSpace(s.commentInput) == body {
				s.commentInput = ""
			}
			s.readerThreads = append(s.readerThreads, th)
		})
	}()
}

func (s *Screen) replyDocThreadAsync(threadID, body string) {
	client := s.client()
	body = strings.TrimSpace(body)
	if client == nil || body == "" {
		return
	}
	go func() {
		cm, err := client.ReplyDocumentCommentThread(context.Background(), threadID, body)
		s.enqueueUI(func() {
			if err != nil {
				s.readerErr = api.PresentError(err)
				return
			}
			s.replyThreadID = ""
			s.replyInput = ""
			for i := range s.readerThreads {
				if s.readerThreads[i].ID == threadID {
					s.readerThreads[i].Comments = append(s.readerThreads[i].Comments, cm)
				}
			}
		})
	}()
}

func (s *Screen) resolveDocThreadAsync(threadID string, resolved bool) {
	client := s.client()
	if client == nil {
		return
	}
	go func() {
		updated, err := client.SetDocumentCommentThreadResolved(context.Background(), threadID, resolved)
		s.enqueueUI(func() {
			if err != nil {
				s.readerErr = api.PresentError(err)
				return
			}
			for i := range s.readerThreads {
				if s.readerThreads[i].ID == updated.ID {
					s.readerThreads[i] = updated
				}
			}
		})
	}()
}

func (s *Screen) saveReaderCopy(doc api.Document) {
	data := s.readerBytes
	if len(data) == 0 {
		return
	}
	go func() {
		tmpDir, err := os.MkdirTemp("", "linger-doc-*")
		if err != nil {
			s.enqueueUI(func() { s.readerErr = api.PresentError(err) })
			return
		}
		defer os.RemoveAll(tmpDir)
		name := filepath.Base(doc.Title)
		if name == "" || name == "." {
			name = doc.ID + ".txt"
		}
		tmpFile := filepath.Join(tmpDir, name)
		if err := os.WriteFile(tmpFile, data, 0o600); err != nil {
			s.enqueueUI(func() { s.readerErr = api.PresentError(err) })
			return
		}
		outPath, err := s.saveCopy(tmpFile, name)
		s.enqueueUI(func() {
			if err != nil {
				if errors.Is(err, errors.ErrUnsupported) {
					s.readerNotice = i18n.T("library.docs.save_copy_headless")
				} else if !errors.Is(err, mygo.ErrCanceled) {
					s.readerErr = api.PresentError(err)
				}
				return
			}
			s.readerNotice = i18n.Tf("library.docs.toast.saved_copy", map[string]any{"path": outPath})
		})
	}()
}

func (s *Screen) viewRenameDocSheet(c *ui.Context) {
	t := c.Theme()
	mobile.Sheet(c, &s.renameSheetOpen, mobile.SheetOptions{
		Detents: []float32{0.45},
		Label:   i18n.T("library.docs.rename_title"),
	}, func() {
		doc := s.readerDoc
		if doc == nil {
			return
		}
		ui.Column(c).FillWidth().Padding(14, 16, 24, 16).Gap(12).Children(func() {
			ui.Text(c, i18n.T("library.docs.rename_title")).FontSize(17).Bold().TextColor(t.Text)
			components.FormField(c, i18n.T("library.docs.title_label"), i18n.T("library.docs.title_placeholder"), &s.renameDraft, false)
			saveBtn := components.PrimaryTouchButton(c, i18n.T("library.docs.save_title"), strings.TrimSpace(s.renameDraft) == "")
			saveBtn.FillWidth()
			if saveBtn.Clicked() {
				s.renameDocAsync(doc.ID, s.renameDraft)
			}
		})
	})
}

func (s *Screen) renameDocAsync(docID, title string) {
	client := s.client()
	title = strings.TrimSpace(title)
	if client == nil || title == "" {
		return
	}
	go func() {
		updated, err := client.UpdateDocumentMetadata(context.Background(), docID, title)
		s.enqueueUI(func() {
			if err != nil {
				s.readerErr = api.PresentError(err)
				return
			}
			cp := updated
			s.readerDoc = &cp
			s.renameSheetOpen = false
			s.replaceDocInList(updated)
			s.readerNotice = i18n.T("library.docs.toast.renamed")
		})
	}()
}

func (s *Screen) viewDeleteDocConfirm(c *ui.Context) {
	doc := s.readerDoc
	if doc == nil {
		s.deleteConfirmOpen = false
		return
	}
	components.ActionSheet(c, &s.deleteConfirmOpen, mobile.ActionSheetOptions{
		Title:   i18n.T("library.docs.delete_title"),
		Message: doc.Title,
		Cancel:  i18n.T("common.cancel"),
	}, mobile.Action{
		Label:       i18n.T("library.docs.delete_btn"),
		Destructive: true,
		OnTap: func() {
			s.deleteDocAsync(doc.ID)
		},
	})
}

func (s *Screen) deleteDocAsync(docID string) {
	client := s.client()
	if client == nil {
		return
	}
	go func() {
		if err := client.DeleteDocument(context.Background(), docID); err != nil {
			s.enqueueUI(func() { s.readerErr = api.PresentError(err) })
			return
		}
		s.enqueueUI(func() {
			s.mu.Lock()
			var filtered []api.Document
			for _, d := range s.documents {
				if d.ID != docID {
					filtered = append(filtered, d)
				}
			}
			s.documents = filtered
			s.mu.Unlock()
			s.readerOpen = false
			s.toast(i18n.T("library.docs.toast.deleted"))
		})
	}()
}

func (s *Screen) viewNewNoteSheet(c *ui.Context) {
	t := c.Theme()
	mobile.Sheet(c, &s.newNoteSheetOpen, mobile.SheetOptions{
		Detents: []float32{0.48},
		Label:   i18n.T("library.docs.new_note_a11y"),
	}, func() {
		ui.Column(c).FillWidth().Padding(14, 16, 24, 16).Gap(12).Children(func() {
			ui.Text(c, i18n.T("library.docs.new_note_title")).FontSize(18).Bold().TextColor(t.Text)
			if s.newNoteErr != "" {
				components.StatusBanner(c, components.ToneDanger, s.newNoteErr, i18n.T("common.dismiss"), func() {
					s.newNoteErr = ""
				})
			}
			components.FormField(c, i18n.T("library.docs.title_label"), i18n.T("library.docs.new_note_placeholder"), &s.newNoteTitle, false)
			lbl := i18n.T("library.docs.create_note")
			if s.newNoteBusy {
				lbl = i18n.T("common.creating")
			}
			btn := components.PrimaryTouchButton(c, lbl, s.newNoteBusy)
			btn.FillWidth()
			if btn.Clicked() {
				s.submitNewNote()
			}
		})
	})
}

func (s *Screen) submitNewNote() {
	client := s.client()
	tenantID := s.tenantID()
	if client == nil || tenantID == "" || s.newNoteBusy {
		return
	}
	title := strings.TrimSpace(s.newNoteTitle)
	s.newNoteBusy = true
	s.newNoteErr = ""
	go func() {
		doc, err := client.CreateDocument(context.Background(), tenantID, nil, "markdown")
		if err == nil && title != "" {
			if renamed, rErr := client.UpdateDocumentMetadata(context.Background(), doc.ID, title); rErr == nil {
				doc = renamed
			}
		}
		s.enqueueUI(func() {
			s.newNoteBusy = false
			if err != nil {
				s.newNoteErr = api.PresentError(err)
				return
			}
			s.newNoteSheetOpen = false
			s.newNoteTitle = ""
			s.replaceDocInList(doc)
			s.openDocument(doc)
		})
	}()
}

func (s *Screen) triggerUploadFile() {
	if s.uploadBusy {
		return
	}
	s.uploadBusy = true
	s.uploadErr = ""
	go func() {
		paths, err := s.openFile(mygo.OpenDialogOptions{Title: i18n.T("library.docs.upload_doc_a11y")})
		if err != nil {
			s.enqueueUI(func() {
				s.uploadBusy = false
				if !errors.Is(err, mygo.ErrCanceled) && !errors.Is(err, errors.ErrUnsupported) {
					s.uploadErr = api.PresentError(err)
				}
			})
			return
		}
		s.uploadLocalPaths(paths)
	}()
}

func (s *Screen) triggerUploadPhoto() {
	if s.uploadBusy {
		return
	}
	s.uploadBusy = true
	s.uploadErr = ""
	go func() {
		paths, err := s.pickImage(context.Background(), imagepicker.Options{Kind: imagepicker.Images})
		if err != nil {
			s.enqueueUI(func() {
				s.uploadBusy = false
				if errors.Is(err, errors.ErrUnsupported) {
					s.uploadErr = i18n.T("library.docs.photo_picker_hint")
				} else if !errors.Is(err, mygo.ErrCanceled) {
					s.uploadErr = api.PresentError(err)
				}
			})
			return
		}
		s.uploadLocalPaths(paths)
	}()
}

func (s *Screen) uploadLocalPaths(paths []string) {
	client := s.client()
	tenantID := s.tenantID()
	if client == nil || tenantID == "" || len(paths) == 0 {
		s.enqueueUI(func() { s.uploadBusy = false })
		return
	}
	p := paths[0]
	data, err := os.ReadFile(p)
	if err != nil {
		s.enqueueUI(func() {
			s.uploadBusy = false
			s.uploadErr = api.PresentError(err)
		})
		return
	}
	name := filepath.Base(p)
	ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
	if ct == "" {
		ct = "application/octet-stream"
	}
	doc, err := client.UploadTenantDocument(context.Background(), tenantID, name, "file", ct, nil, data, "")
	s.enqueueUI(func() {
		s.uploadBusy = false
		if err != nil {
			s.uploadErr = api.PresentError(err)
			return
		}
		s.replaceDocInList(doc)
		s.toast(i18n.Tf("library.docs.toast.uploaded", map[string]any{"name": doc.Title}))
	})
}

func (s *Screen) replaceDocInList(doc api.Document) {
	s.mu.Lock()
	found := false
	for i := range s.documents {
		if s.documents[i].ID == doc.ID {
			s.documents[i] = doc
			found = true
			break
		}
	}
	if !found {
		s.documents = append([]api.Document{doc}, s.documents...)
	}
	nodeFound := false
	docCopy := doc
	for i := range s.myTree.Items {
		if s.myTree.Items[i].DocumentID == doc.ID || (s.myTree.Items[i].Document != nil && s.myTree.Items[i].Document.ID == doc.ID) {
			s.myTree.Items[i].Document = &docCopy
			nodeFound = true
			break
		}
	}
	if !nodeFound {
		var parentPtr *string
		if s.docFolderID != "" {
			p := s.docFolderID
			parentPtr = &p
		}
		node := api.DocumentTreeNode{
			ID:         "node_" + doc.ID,
			NodeKind:   "document",
			ParentID:   parentPtr,
			DocumentID: doc.ID,
			Document:   &docCopy,
			CreatedAt:  doc.CreatedAt,
			UpdatedAt:  doc.UpdatedAt,
		}
		s.myTree.Items = append([]api.DocumentTreeNode{node}, s.myTree.Items...)
	}
	s.mu.Unlock()
	if cs := s.cacheStore(); cs != nil {
		_ = cs.UpsertDocuments(context.Background(), []api.Document{doc})
	}
}

func isImageDoc(doc api.Document, ct string) bool {
	if strings.HasPrefix(strings.ToLower(ct), "image/") {
		return true
	}
	ext := strings.ToLower(filepath.Ext(doc.Title))
	return ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".gif" || ext == ".webp"
}

func isHTMLDoc(doc api.Document, ct string) bool {
	if strings.Contains(strings.ToLower(ct), "text/html") || strings.EqualFold(doc.Format, "html") {
		return true
	}
	ext := strings.ToLower(filepath.Ext(doc.Title))
	return ext == ".html" || ext == ".htm"
}

func isCodeDoc(doc api.Document, _ string) bool {
	if strings.EqualFold(doc.Format, "code") {
		return true
	}
	ext := strings.ToLower(filepath.Ext(doc.Title))
	switch ext {
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".py", ".rs", ".json", ".yaml", ".yml", ".sql", ".sh", ".css", ".toml":
		return true
	default:
		return false
	}
}
