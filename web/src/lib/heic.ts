// WhatsApp does not take HEIC/HEIF, the format of iPhone photos and of recent macOS captures. A browser that can read it (Safari) hands us
// the picture already decoded, so it is sent as JPEG; any other keeps the file as it is and the server answers why it refuses.

/** Same ceiling as the server (12 megapixels): an iPhone photo is slightly above it. */
const MAX_PIXELS = 12_000_000

const isHeic = (file: File) => /^image\/hei[cf]/i.test(file.type) || /\.hei[cf]$/i.test(file.name)

export async function heicToJpeg(file: File): Promise<File> {
  if (!isHeic(file) || typeof createImageBitmap !== 'function') return file
  try {
    const picture = await createImageBitmap(file)
    const scale = Math.min(1, Math.sqrt(MAX_PIXELS / (picture.width * picture.height)))
    const canvas = document.createElement('canvas')
    canvas.width = Math.floor(picture.width * scale)
    canvas.height = Math.floor(picture.height * scale)
    const ctx = canvas.getContext('2d')
    if (!ctx) return file
    ctx.fillStyle = '#fff' // JPEG has no transparency
    ctx.fillRect(0, 0, canvas.width, canvas.height)
    ctx.drawImage(picture, 0, 0, canvas.width, canvas.height)
    picture.close()
    const jpeg = await new Promise<Blob | null>((resolve) => canvas.toBlob(resolve, 'image/jpeg', 0.92))
    if (!jpeg) return file
    return new File([jpeg], `${file.name.replace(/\.hei[cf]$/i, '')}.jpg`, { type: 'image/jpeg' })
  } catch {
    return file
  }
}
