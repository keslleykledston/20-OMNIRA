import { afterEach, describe, expect, it, vi } from 'vitest'
import { heicToJpeg } from '../lib/heic'

const heic = () => new File(['x'], 'IMG_1.HEIC', { type: 'image/heic' })
afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('heicToJpeg', () => {
  it('sends a JPEG inside the 12 MP limit when the browser can read the photo', async () => {
    const close = vi.fn()
    vi.stubGlobal('createImageBitmap', vi.fn().mockResolvedValue({ width: 4032, height: 3024, close }))
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue({ fillRect: vi.fn(), drawImage: vi.fn() } as unknown as ReturnType<HTMLCanvasElement['getContext']>)
    let pixels = 0
    vi.spyOn(HTMLCanvasElement.prototype, 'toBlob').mockImplementation(function (this: HTMLCanvasElement, done, type) {
      pixels = this.width * this.height
      done(new Blob(['jpeg'], { type }))
    })
    const out = await heicToJpeg(heic())
    expect(out.name).toBe('IMG_1.jpg')
    expect(out.type).toBe('image/jpeg')
    expect(pixels).toBeLessThanOrEqual(12_000_000)
    expect(pixels).toBeGreaterThan(11_900_000)
    expect(close).toHaveBeenCalled()
  })

  it('keeps the file when the browser cannot read it, and never touches another type', async () => {
    const decode = vi.fn().mockRejectedValue(new Error('unsupported'))
    vi.stubGlobal('createImageBitmap', decode)
    const photo = heic()
    expect(await heicToJpeg(photo)).toBe(photo)
    const png = new File(['x'], 'a.png', { type: 'image/png' })
    expect(await heicToJpeg(png)).toBe(png)
    expect(decode).toHaveBeenCalledTimes(1)
  })
})
