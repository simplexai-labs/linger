package main

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	winSettings2016NS  = "http://schemas.microsoft.com/SMI/2016/WindowsSettings"
	win10SupportedOSID = "{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"
	rtManifestTypeID   = 24
	createProcessManID = 1
	subDirFlag         = 0x80000000
	arm64Addr32NBReloc = 0x0002
	amd64Addr32NBReloc = 0x0003
)

func TestWindowsCommandsEmbedLongPathAwareManifest(t *testing.T) {
	t.Parallel()

	moduleRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("resolve module root: %v", err)
	}

	commands := []string{
		"linger-computer-daemon",
		"linger-computer",
		"linger-computer-launcher",
		"linger-pi-launcher",
		"linger-teamhub-launcher",
	}

	outDir := t.TempDir()
	for _, cmdName := range commands {
		t.Run(cmdName+"/windows-amd64", func(t *testing.T) {
			exePath := filepath.Join(outDir, cmdName+"-amd64.exe")
			buildWindowsBinary(t, moduleRoot, "./cmd/"+cmdName, "amd64", exePath)
			manifest := readPEManifest(t, exePath)
			assertLongPathAwareManifest(t, manifest)
			verifyWindowsActCtxLongPathAware(t, exePath)
		})
	}

	// Cross-compile one lightweight command for windows/arm64 end-to-end and
	// validate every command's checked-in COFF .syso headers.
	t.Run("linger-pi-launcher/windows-arm64", func(t *testing.T) {
		exePath := filepath.Join(outDir, "linger-pi-launcher-arm64.exe")
		buildWindowsBinary(t, moduleRoot, "./cmd/linger-pi-launcher", "arm64", exePath)
		manifest := readPEManifest(t, exePath)
		assertLongPathAwareManifest(t, manifest)
	})

	for _, cmdName := range commands {
		verifySysoCOFF(t, filepath.Join(moduleRoot, "cmd", cmdName, "rsrc_windows_amd64.syso"), pe.IMAGE_FILE_MACHINE_AMD64, amd64Addr32NBReloc)
		verifySysoCOFF(t, filepath.Join(moduleRoot, "cmd", cmdName, "rsrc_windows_arm64.syso"), pe.IMAGE_FILE_MACHINE_ARM64, arm64Addr32NBReloc)
	}
}

func buildWindowsBinary(t *testing.T, moduleRoot, pkg, goarch, outPath string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-o", outPath, pkg)
	cmd.Dir = moduleRoot
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=windows", "GOARCH="+goarch)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build %s for windows/%s failed: %v\n%s", pkg, goarch, err, string(output))
	}
}

func readPEManifest(t *testing.T, exePath string) string {
	t.Helper()
	file, err := pe.Open(exePath)
	if err != nil {
		t.Fatalf("open PE %s: %v", exePath, err)
	}
	defer file.Close()

	sect := file.Section(".rsrc")
	if sect == nil {
		t.Fatalf("%s has no .rsrc section", exePath)
	}
	data, err := sect.Data()
	if err != nil {
		t.Fatalf("read .rsrc from %s: %v", exePath, err)
	}

	typeDir, ok := findResourceDirEntry(t, data, 0, rtManifestTypeID)
	if !ok || typeDir&subDirFlag == 0 {
		t.Fatalf("%s has no RT_MANIFEST (type 24) directory", exePath)
	}
	idDir, ok := findResourceDirEntry(t, data, int(typeDir&^subDirFlag), createProcessManID)
	if !ok || idDir&subDirFlag == 0 {
		t.Fatalf("%s has no RT_MANIFEST resource ID 1", exePath)
	}
	langOffset := int(idDir &^ subDirFlag)
	if langOffset+24 > len(data) {
		t.Fatalf("%s truncated language resource directory", exePath)
	}
	leafOffset := int(binary.LittleEndian.Uint32(data[langOffset+20 : langOffset+24]))
	if leafOffset&subDirFlag != 0 || leafOffset+16 > len(data) {
		t.Fatalf("%s invalid RT_MANIFEST leaf offset %#x", exePath, leafOffset)
	}

	dataRVA := binary.LittleEndian.Uint32(data[leafOffset : leafOffset+4])
	size := binary.LittleEndian.Uint32(data[leafOffset+4 : leafOffset+8])
	if dataRVA < sect.VirtualAddress {
		t.Fatalf("%s RT_MANIFEST RVA %#x precedes .rsrc VA %#x", exePath, dataRVA, sect.VirtualAddress)
	}
	payloadOffset := int(dataRVA - sect.VirtualAddress)
	if payloadOffset+int(size) > len(data) {
		t.Fatalf("%s RT_MANIFEST payload [%d:%d] exceeds .rsrc (%d)", exePath, payloadOffset, payloadOffset+int(size), len(data))
	}
	return string(bytes.TrimPrefix(data[payloadOffset:payloadOffset+int(size)], []byte{0xEF, 0xBB, 0xBF}))
}

func findResourceDirEntry(t *testing.T, data []byte, dirOffset int, wantID uint32) (uint32, bool) {
	t.Helper()
	if dirOffset+16 > len(data) {
		t.Fatalf("resource directory offset %d out of bounds (%d)", dirOffset, len(data))
	}
	nNamed := int(binary.LittleEndian.Uint16(data[dirOffset+12 : dirOffset+14]))
	nID := int(binary.LittleEndian.Uint16(data[dirOffset+14 : dirOffset+16]))
	for i := range nNamed + nID {
		entryOffset := dirOffset + 16 + i*8
		if entryOffset+8 > len(data) {
			t.Fatalf("resource directory entry %d out of bounds", i)
		}
		id := binary.LittleEndian.Uint32(data[entryOffset : entryOffset+4])
		target := binary.LittleEndian.Uint32(data[entryOffset+4 : entryOffset+8])
		if id == wantID {
			return target, true
		}
	}
	return 0, false
}

func assertLongPathAwareManifest(t *testing.T, manifestXML string) {
	t.Helper()
	decoder := xml.NewDecoder(strings.NewReader(manifestXML))
	var hasLongPathAware, hasAsInvoker, hasWin10Compat, hasActiveCodePage bool
	for {
		tok, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("parse RT_MANIFEST XML: %v\n%s", err, manifestXML)
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch start.Name.Local {
		case "longPathAware":
			if start.Name.Space != winSettings2016NS {
				t.Fatalf("longPathAware namespace = %q, want %q", start.Name.Space, winSettings2016NS)
			}
			var val string
			if err := decoder.DecodeElement(&val, &start); err != nil {
				t.Fatalf("decode longPathAware element: %v", err)
			}
			if strings.TrimSpace(val) == "true" {
				hasLongPathAware = true
			}
		case "requestedExecutionLevel":
			var level, uiAccess string
			for _, attr := range start.Attr {
				switch attr.Name.Local {
				case "level":
					level = attr.Value
				case "uiAccess":
					uiAccess = attr.Value
				}
			}
			if level == "asInvoker" && uiAccess == "false" {
				hasAsInvoker = true
			}
		case "supportedOS":
			for _, attr := range start.Attr {
				if attr.Name.Local == "Id" && attr.Value == win10SupportedOSID {
					hasWin10Compat = true
				}
			}
		case "activeCodePage":
			hasActiveCodePage = true
		}
	}
	if !hasLongPathAware {
		t.Fatalf("RT_MANIFEST missing <longPathAware>true</longPathAware>:\n%s", manifestXML)
	}
	if !hasAsInvoker {
		t.Fatalf("RT_MANIFEST missing requestedExecutionLevel asInvoker:\n%s", manifestXML)
	}
	if !hasWin10Compat {
		t.Fatalf("RT_MANIFEST missing Windows 10/11 supportedOS GUID:\n%s", manifestXML)
	}
	if hasActiveCodePage {
		t.Fatalf("RT_MANIFEST must not declare activeCodePage:\n%s", manifestXML)
	}
}

func verifySysoCOFF(t *testing.T, sysoPath string, wantMachine, wantRelocType uint16) {
	t.Helper()
	file, err := pe.Open(sysoPath)
	if err != nil {
		t.Fatalf("open COFF %s: %v", sysoPath, err)
	}
	defer file.Close()

	if file.FileHeader.Machine != wantMachine {
		t.Fatalf("%s Machine = %#x, want %#x", sysoPath, file.FileHeader.Machine, wantMachine)
	}
	sect := file.Section(".rsrc")
	if sect == nil {
		t.Fatalf("%s missing .rsrc section", sysoPath)
	}
	if len(sect.Relocs) != 1 || sect.Relocs[0].Type != wantRelocType {
		t.Fatalf("%s .rsrc relocs = %+v, want single type %#x", sysoPath, sect.Relocs, wantRelocType)
	}
}
