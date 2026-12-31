//! Pictures of people that come from outside: chosen from a file, or from the
//! account they signed in with.

use std::{io::Cursor, path::Path, sync::Arc};

use gpui::{Image, ImageFormat};
use image::{DynamicImage, ImageDecoder, ImageReader, imageops::FilterType};

/// The most pixels a picture has across and down. The server takes up to 1024.
const SIDE: u32 = 512;
/// Bigger files aren't pictures of people.
const MAX_FILE: u64 = 64 << 20;

/// Makes the square in the middle of a picture small enough to keep. Returns it as
/// PNG, or nothing if it isn't a picture.
pub fn small(bytes: &[u8]) -> Option<Vec<u8>> {
    let mut decoder = ImageReader::new(Cursor::new(bytes)).with_guessed_format().ok()?.into_decoder().ok()?;
    // Phones store photos on their side, with a note about which way is up.
    let orientation = decoder.orientation().ok()?;
    let mut picture = DynamicImage::from_decoder(decoder).ok()?;
    picture.apply_orientation(orientation);

    let side = picture.width().min(picture.height());
    let (x, y) = ((picture.width() - side) / 2, (picture.height() - side) / 2);
    let mut square = picture.crop_imm(x, y, side, side);
    if side > SIDE {
        square = square.resize_exact(SIDE, SIDE, FilterType::Triangle);
    }
    let plain: DynamicImage =
        if square.color().has_alpha() { square.into_rgba8().into() } else { square.into_rgb8().into() };
    let mut png = Cursor::new(Vec::new());
    plain.write_to(&mut png, image::ImageFormat::Png).ok()?;
    Some(png.into_inner())
}

/// The same for a file.
pub fn read(path: &Path) -> Option<Vec<u8>> {
    let file = std::fs::metadata(path).ok()?;
    if !file.is_file() || file.len() > MAX_FILE {
        return None;
    }
    small(&std::fs::read(path).ok()?)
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
