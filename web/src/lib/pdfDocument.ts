import type { PDFDocumentProxy } from 'pdfjs-dist';

export type PdfDocument = PDFDocumentProxy;

let worker: Worker | null = null;

// Opens a PDF for drawing on a canvas. A received file is hostile until proven otherwise: the server answers it sandboxed and as a download, so the
// browser's own viewer never opens it in the app's origin, and here it is only read and drawn (no scripts, forms or links of the document run; pdf.js without
// eval). The library is heavy and only loads when somebody opens a PDF.
export async function openPdf(data: ArrayBuffer): Promise<{ doc: PdfDocument; close: () => void }> {
  const [pdfjs, { default: PdfWorker }] = await Promise.all([
    import('pdfjs-dist/legacy/build/pdf.mjs'),
    // as a worker of the bundle (a .js file of this origin): the page's CSP allows nothing else
    import('pdfjs-dist/legacy/build/pdf.worker.min.mjs?worker'),
  ]);
  worker ??= new PdfWorker();
  pdfjs.GlobalWorkerOptions.workerPort = worker;
  const task = pdfjs.getDocument({ data, isEvalSupported: false, enableXfa: false });
  try {
    return { doc: await task.promise, close: () => void task.destroy() };
  } catch (err) {
    void task.destroy();
    throw err;
  }
}
