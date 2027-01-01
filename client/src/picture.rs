//! Pictures that come from outside: of people, chosen from a file or from the
//! account they signed in with, and what's in the user's files.

use std::{io::Cursor, path::Path, sync::Arc};

use gpui::{Image, ImageFormat};
use image::{DynamicImage, ImageDecoder, ImageReader, imageops::FilterType};

/// The most pixels a picture has across and down. The server takes up to 1024.
const SIDE: u32 = 512;
/// Bigger files take too long to read.
const MAX_FILE: u64 = 64 << 20;

/// Reads a picture, the right way up.
fn decode(bytes: &[u8]) -> Option<DynamicImage> {
    let mut decoder = ImageReader::new(Cursor::new(bytes)).with_guessed_format().ok()?.into_decoder().ok()?;
    // Phones store photos on their side, with a note about which way is up.
    let orientation = decoder.orientation().ok()?;
    let mut picture = DynamicImage::from_decoder(decoder).ok()?;
    picture.apply_orientation(orientation);
    Some(picture)
}

fn png(picture: DynamicImage) -> Option<Vec<u8>> {
    let plain: DynamicImage =
        if picture.color().has_alpha() { picture.into_rgba8().into() } else { picture.into_rgb8().into() };
    let mut png = Cursor::new(Vec::new());
    plain.write_to(&mut png, image::ImageFormat::Png).ok()?;
    Some(png.into_inner())
}

/// Makes the square in the middle of a picture small enough to keep. Returns it as
/// PNG, or nothing if it isn't a picture.
pub fn small(bytes: &[u8]) -> Option<Vec<u8>> {
    let picture = decode(bytes)?;
    let side = picture.width().min(picture.height());
    let (x, y) = ((picture.width() - side) / 2, (picture.height() - side) / 2);
    let mut square = picture.crop_imm(x, y, side, side);
    if side > SIDE {
        square = square.resize_exact(SIDE, SIDE, FilterType::Triangle);
    }
    png(square)
}

fn contents(path: &Path) -> Option<Vec<u8>> {
    let file = std::fs::metadata(path).ok()?;
    if !file.is_file() || file.len() > MAX_FILE {
        return None;
    }
    std::fs::read(path).ok()
}

/// The same for a file.
pub fn read(path: &Path) -> Option<Vec<u8>> {
    small(&contents(path)?)
}

/// Whether a file could be a picture that `look` can show, by its name and size.
pub fn shows(name: &str, size: u64) -> bool {
    let ending = Path::new(name).extension().unwrap_or_default().to_ascii_lowercase();
    size <= MAX_FILE && ["gif", "jpeg", "jpg", "png", "webp"].iter().any(|known| ending == *known)
}

/// All of a picture in a file, small enough to show in a card.
pub fn look(path: &Path) -> Option<Arc<Image>> {
    let mut picture = decode(&contents(path)?)?;
    if picture.width().max(picture.height()) > 2 * SIDE {
        picture = picture.resize(2 * SIDE, 2 * SIDE, FilterType::Triangle);
    }
    Some(image(&png(picture)?))
}

/// To draw what `small` made.
pub fn image(png: &[u8]) -> Arc<Image> {
    Arc::new(Image::from_bytes(ImageFormat::Png, png.to_vec()))
}

#[cfg(test)]
pub mod tests {
    use image::{ImageFormat, Rgb, RgbImage};

    use super::*;

    const RED: Rgb<u8> = Rgb([255, 0, 0]);
    const BLUE: Rgb<u8> = Rgb([0, 0, 255]);

    /// Red, with a blue strip at the left.
    pub fn sample(width: u32, height: u32, strip: u32, format: ImageFormat) -> Vec<u8> {
        let picture = RgbImage::from_fn(width, height, |x, _| if x < strip { BLUE } else { RED });
        let mut bytes = Cursor::new(Vec::new());
        picture.write_to(&mut bytes, format).unwrap();
        bytes.into_inner()
    }

    fn open(png: &[u8]) -> RgbImage {
        image::load_from_memory_with_format(png, ImageFormat::Png).unwrap().into_rgb8()
    }

    #[test]
    fn takes_the_middle() {
        // The strip is outside the middle square.
        let square = open(&small(&sample(2000, 1000, 400, ImageFormat::Png)).unwrap());
        assert_eq!((square.dimensions(), *square.get_pixel(0, 0)), ((SIDE, SIDE), RED));
        let square = open(&small(&sample(30, 40, 10, ImageFormat::Png)).unwrap());
        assert_eq!((square.dimensions(), *square.get_pixel(0, 0)), ((30, 30), BLUE));
    }

    #[test]
    fn shows_all_of_a_picture() {
        let path = std::env::temp_dir().join(format!("renao-look-{}.png", std::process::id()));
        for ((width, height), want) in [((3000, 1000), (1024, 341)), ((30, 40), (30, 40))] {
            std::fs::write(&path, sample(width, height, 10, ImageFormat::Png)).unwrap();
            assert_eq!(open(look(&path).unwrap().bytes()).dimensions(), want);
        }
        std::fs::remove_file(&path).unwrap();
        assert!(look(&path).is_none());
        for (name, size, want) in [("a.JPG", 9, true), ("b.png", 65 << 20, false), ("jpg", 9, false), ("c.heic", 9, false)] {
            assert_eq!(shows(name, size), want, "{name}");
        }
    }

    #[test]
    fn turns_photos_upright() {
        let mut photo = sample(64, 64, 32, ImageFormat::Jpeg);
        // A note that says to turn it a quarter to the right.
        let mut note = b"\xff\xe1\x00\x22Exif\0\0MM\0*\0\0\0\x08\0\x01".to_vec();
        note.extend(b"\x01\x12\0\x03\0\0\0\x01\0\x06\0\0\0\0\0\0");
        photo.splice(2..2, note);
        let upright = open(&small(&photo).unwrap());
        // What was at the left is at the top.
        assert!(upright.get_pixel(60, 4)[2] > 200 && upright.get_pixel(4, 60)[0] > 200);
    }

    #[test]
    fn refuses_what_isnt_a_picture() {
        assert_eq!(small(b"%PDF-1.7"), None);
        assert_eq!(small(&sample(64, 64, 0, ImageFormat::Png)[..60]), None);
        assert_eq!(read(Path::new("/")), None);
        assert_eq!(read(Path::new("/nowhere/me.png")), None);
    }
}
