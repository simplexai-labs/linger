import {
  ArrowLeft01Icon,
  ArrowRight01Icon,
  ZoomInAreaIcon,
  ZoomOutAreaIcon,
} from "@hugeicons/core-free-icons";

import { Button } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import { useT } from "@/i18n/use-translation";
import { filePreviewMessages as m } from "./file-preview.messages";
import { maxPdfScale, minPdfScale, pdfScaleStep } from "./pdf-preview-layout";

export interface PdfPreviewToolbarProps {
  numPages?: number;
  onChangePage: (next: number) => void;
  onChangeScale: (next: number) => void;
  pageNumber: number;
  scale: number;
}

export function PdfPreviewToolbar({
  numPages,
  onChangePage,
  onChangeScale,
  pageNumber,
  scale,
}: PdfPreviewToolbarProps) {
  const t = useT();
  return (
    <div className="flex h-11 shrink-0 items-center justify-center gap-1 bg-app-surface px-2">
      <Button
        aria-label={t(m.previousPdfPage)}
        disabled={!numPages || pageNumber <= 1}
        onClick={() => onChangePage(pageNumber - 1)}
        size="icon"
        tone="ghost"
      >
        <Icon icon={ArrowLeft01Icon} />
      </Button>
      <span className="min-w-24 text-center text-xs text-app-muted">
        {numPages
          ? t(m.pdfPageOfTotal, {
              page: pageNumber,
              total: numPages,
            })
          : t(m.pdfLoading)}
      </span>
      <Button
        aria-label={t(m.nextPdfPage)}
        disabled={!numPages || pageNumber >= numPages}
        onClick={() => onChangePage(pageNumber + 1)}
        size="icon"
        tone="ghost"
      >
        <Icon icon={ArrowRight01Icon} />
      </Button>
      <span className="mx-1 h-5 w-px bg-app-border" />
      <Button
        aria-label={t(m.zoomPdfOut)}
        disabled={scale <= minPdfScale}
        onClick={() => onChangeScale(scale - pdfScaleStep)}
        size="icon"
        tone="ghost"
      >
        <Icon icon={ZoomOutAreaIcon} />
      </Button>
      <Button
        aria-label={t(m.zoomPdfIn)}
        disabled={scale >= maxPdfScale}
        onClick={() => onChangeScale(scale + pdfScaleStep)}
        size="icon"
        tone="ghost"
      >
        <Icon icon={ZoomInAreaIcon} />
      </Button>
    </div>
  );
}
