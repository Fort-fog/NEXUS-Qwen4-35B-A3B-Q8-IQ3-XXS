package store

// seedProduct is the static definition of one demo catalog product.
type seedProduct struct {
	Slug       string
	SKU        string
	Name       string
	Brand      string
	Category   string // category slug
	Summary    string
	Prose      []string // markdown paragraphs
	PriceCents int64
	CompareAt  *int64 // optional; must be >= PriceCents
	Stock      int
	Threshold  int
	Rating     float64
	Reviews    int
	Featured   bool
	Draft      bool // unpublished demo product
	Glyph      string
	Specs      []seedSpec
}

type seedSpec struct{ K, V string }

func p64(v int64) *int64 { return &v }

// seedCategories defines the six storefront categories.
var seedCategories = []struct {
	Slug, Name, Tagline, Description string
	Sort                             int
	Palette                          []string
	Glyph                            string
}{
	{
		Slug: "audio", Name: "Audio", Tagline: "Sound, engineered obsessively",
		Description: "Headphones, speakers and sound systems tuned by mastering engineers for listeners who notice.",
		Sort:        1, Palette: []string{"#0B0F1A", "#16213E", "#E8B34B"}, Glyph: "headphones",
	},
	{
		Slug: "laptops", Name: "Laptops", Tagline: "Computing without compromise",
		Description: "Ultrabooks, creator machines and gaming laptops with displays you can trust and batteries that last.",
		Sort:        2, Palette: []string{"#0D1117", "#1F2937", "#60A5FA"}, Glyph: "laptop",
	},
	{
		Slug: "phones", Name: "Phones", Tagline: "The centre of your universe",
		Description: "Flagship and mid-range phones with computational photography and all-day battery life.",
		Sort:        3, Palette: []string{"#10141F", "#232946", "#F07167"}, Glyph: "phone",
	},
	{
		Slug: "displays", Name: "Displays", Tagline: "See everything, properly",
		Description: "Colour-calibrated monitors and ultrawides for work, creation and play.",
		Sort:        4, Palette: []string{"#0A0E14", "#1B2A4A", "#7DD3FC"}, Glyph: "monitor",
	},
	{
		Slug: "wearables", Name: "Wearables", Tagline: "Health, on your terms",
		Description: "Smartwatches, bands and rings that track recovery, training and sleep with clinical-grade sensors.",
		Sort:        5, Palette: []string{"#12100E", "#2D2A26", "#F4A261"}, Glyph: "watch",
	},
	{
		Slug: "accessories", Name: "Accessories", Tagline: "The finishing touches",
		Description: "Chargers, hubs, cables and peripherals built to survive the backpack test.",
		Sort:        6, Palette: []string{"#0C0F0A", "#1E2A1C", "#A3B18A"}, Glyph: "charger",
	},
}

// seedProducts defines 29 realistic demo products (27 published, 2 drafts).
var seedProducts = []seedProduct{
	// ---- Audio -------------------------------------------------------
	{
		Slug: "auric-halo-x1-headphones", SKU: "AUR-HPX1-BLK", Name: "Auric Halo X1 Wireless Headphones",
		Brand: "Auric Audio", Category: "audio",
		Summary: "Flagship over-ear headphones with adaptive noise cancelling and 60-hour battery life.",
		Prose: []string{
			"The Halo X1 pairs a 42mm beryllium-coated driver with a six-microphone adaptive ANC array that re-tunes itself 500 times per second. The result is a quiet cabin on a plane and a recording studio on a busy street.",
			"A forged-yoke headband and pressure-relieving lambskin cushions keep long listening sessions comfortable, while multipoint Bluetooth 5.4 keeps your laptop and phone connected at the same time.",
		},
		PriceCents: 34900, CompareAt: p64(39900), Stock: 42, Threshold: 8,
		Rating: 4.8, Reviews: 1284, Featured: true, Glyph: "headphones",
		Specs: []seedSpec{
			{"Driver", "42 mm beryllium-coated dynamic"},
			{"Battery", "60 h (ANC on: 40 h)"},
			{"Codec", "LDAC, aptX Lossless, AAC"},
			{"ANC", "Adaptive hybrid, -48 dB"},
			{"Weight", "268 g"},
			{"Connectivity", "Bluetooth 5.4 multipoint, USB-C audio"},
		},
	},
	{
		Slug: "auric-halo-buds-pro", SKU: "AUR-HBP-SLV", Name: "Auric Halo Buds Pro",
		Brand: "Auric Audio", Category: "audio",
		Summary: "True-wireless earbuds with spatial audio, adaptive ANC and a pocketable charging case.",
		Prose: []string{
			"Halo Buds Pro shrink flagship noise cancelling into 4.9 grams per side. Transparency mode is so natural that most listeners forget the buds are in.",
			"The case adds three full charges and supports both USB-C and Qi wireless top-ups; ten minutes on the pad buys two hours of playback.",
		},
		PriceCents: 17900, Stock: 128, Threshold: 20,
		Rating: 4.6, Reviews: 2311, Glyph: "earbuds",
		Specs: []seedSpec{
			{"Driver", "11 mm dual-layer"},
			{"Battery", "9 h + 27 h case"},
			{"ANC", "Adaptive, -38 dB"},
			{"Water resistance", "IPX5"},
			{"Weight", "4.9 g per bud"},
		},
	},
	{
		Slug: "vantiv-arc-300-soundbar", SKU: "VAN-ASB300-BLK", Name: "Vantiv Arc 300 Dolby Atmos Soundbar",
		Brand: "Vantiv", Category: "audio",
		Summary: "5.1.4-channel Atmos soundbar with wireless subwoofer and room correction.",
		Prose: []string{
			"Nine drivers, including four up-firing units, place objects above the listener without a single ceiling speaker. Built-in room correction maps your living room in ten seconds with the included microphone.",
			"HDMI eARC passthrough handles 4K120 and Dolby Vision, and the low-profile bar fits under a 55-inch panel.",
		},
		PriceCents: 59900, Stock: 17, Threshold: 5,
		Rating: 4.5, Reviews: 486, Featured: true, Glyph: "soundbar",
		Specs: []seedSpec{
			{"Channels", "5.1.4"},
			{"Output", "580 W total"},
			{"Passthrough", "HDMI eARC, 4K120"},
			{"Room correction", "Auto (mic included)"},
			{"Subwoofer", "Wireless, 8-inch"},
		},
	},
	{
		Slug: "kardo-stone-mini-speaker", SKU: "KAR-SMK-GRY", Name: "Kardo Stone Mini Speaker",
		Brand: "Kardo Sound", Category: "audio",
		Summary: "Palm-sized Bluetooth speaker with surprisingly deep bass and 24-hour battery.",
		Prose: []string{
			"A passive radiator on each flank turns this 12cm pebble into a room-filler. The cast-aluminium grille survives drops that would kill fabric-jacketed rivals.",
			"Pair two units for stereo, or take one to the beach - it is dust and water tight to IP67.",
		},
		PriceCents: 8900, Stock: 4, Threshold: 10, // low stock demo
		Rating: 4.3, Reviews: 903, Glyph: "speaker",
		Specs: []seedSpec{
			{"Output", "20 W"},
			{"Battery", "24 h"},
			{"Water resistance", "IP67"},
			{"Weight", "540 g"},
		},
	},
	{
		Slug: "mutec-studio-one-monitors", SKU: "MTC-SO1-PRT", Name: "Mutec Studio One Reference Monitors (Pair)",
		Brand: "Mutec Labs", Category: "audio",
		Summary: "Near-field studio monitors with a flat response curve trusted in mastering suites.",
		Prose: []string{
			"A woven-middlemid woofer and a silk-dome tweeter cross over at 2.3 kHz with ±1.5 dB from 45 Hz to 22 kHz. The rear port is switchable for wall-side placement.",
			"Balanced XLR and TRS inputs, plus a front panel headphone out, make these as usable at the desk as they are in the control room.",
		},
		PriceCents: 129900, Stock: 9, Threshold: 3,
		Rating: 4.9, Reviews: 167, Glyph: "speaker",
		Specs: []seedSpec{
			{"Response", "45 Hz - 22 kHz ±1.5 dB"},
			{"Amplification", "80 W Class-D (woofer)"},
			{"Inputs", "XLR, 1/4\" TRS, RCA"},
			{"Cabinet", "21 L MDF, slate finish"},
		},
	},
	// ---- Laptops ------------------------------------------------------
	{
		Slug: "nordmark-vertex-14", SKU: "NRD-VX14-SLV", Name: "Nordmark Vertex 14 Ultrabook",
		Brand: "Nordmark", Category: "laptops",
		Summary: "1.1 kg magnesium ultrabook with a 3K 120Hz display and 19-hour battery.",
		Prose: []string{
			"The Vertex 14 is machined from a single magnesium billet and weighs less than most 13-inch rivals. Its 120Hz 3K panel covers 100% of DCI-P3 and ships factory-calibrated to Delta-E < 1.",
			"Fanless above 60% battery, whisper-quiet below it: the vapour chamber keeps the chassis under 35°C during sustained exports.",
		},
		PriceCents: 149900, Stock: 31, Threshold: 6,
		Rating: 4.7, Reviews: 754, Featured: true, Glyph: "laptop",
		Specs: []seedSpec{
			{"CPU", "Octa-core 12-thread, 5.1 GHz boost"},
			{"Memory", "24 GB LPDDR5X"},
			{"Storage", "1 TB NVMe Gen4"},
			{"Display", "14.2\" 3K 120Hz, 100% DCI-P3"},
			{"Battery", "19 h video playback"},
			{"Weight", "1.1 kg"},
		},
	},
	{
		Slug: "nordmark-vertex-16-pro", SKU: "NRD-VX16-GRY", Name: "Nordmark Vertex 16 Pro",
		Brand: "Nordmark", Category: "laptops",
		Summary: "16-inch creator laptop with a mini-LED display and discrete graphics.",
		Prose: []string{
			"2,548 mini-LED backlight zones give the Vertex 16 Pro true HDR highlights without blooming. Colour volume switches between sRGB, DCI-P3 and Rec.2020 from the keyboard.",
			"A 12GB GPU and a six-heatpipe cooler hold full clocks through hour-long renders while the 96 Wh battery keeps mobile sessions alive.",
		},
		PriceCents: 229900, CompareAt: p64(249900), Stock: 12, Threshold: 4,
		Rating: 4.6, Reviews: 389, Glyph: "laptop",
		Specs: []seedSpec{
			{"CPU", "14-core, 5.4 GHz boost"},
			{"GPU", "12 GB GDDR6 discrete"},
			{"Memory", "32 GB DDR5"},
			{"Storage", "2 TB NVMe Gen4"},
			{"Display", "16\" mini-LED 3.2K 165Hz"},
			{"Weight", "2.0 kg"},
		},
	},
	{
		Slug: "aureus-feather-air-13", SKU: "AUR-FA13-SLV", Name: "Aureus Feather Air 13",
		Brand: "Aureus", Category: "laptops",
		Summary: "Sub-1kg fanless laptop for writers and travellers who value silence.",
		Prose: []string{
			"At 890 grams the Feather Air disappears into a tote. An arc-shaped carbon deck keeps flex out of the keyboard without adding weight.",
			"The 13.3\" matte panel is tuned for text: 495 nits, DC dimming and a 16:10 ratio that fits a full page of manuscript.",
		},
		PriceCents: 109900, Stock: 55, Threshold: 10,
		Rating: 4.4, Reviews: 612, Glyph: "laptop",
		Specs: []seedSpec{
			{"CPU", "6-core efficient, fanless"},
			{"Memory", "16 GB LPDDR5"},
			{"Storage", "512 GB NVMe"},
			{"Display", "13.3\" 16:10 matte, 495 nits"},
			{"Battery", "17 h"},
			{"Weight", "890 g"},
		},
	},
	{
		Slug: "stratos-forge-15-gaming", SKU: "STR-FG15-BLK", Name: "Stratos Forge 15 Gaming Laptop",
		Brand: "Stratos", Category: "laptops",
		Summary: "Esports-ready 15-inch laptop with a 240Hz QHD panel and per-key RGB.",
		Prose: []string{
			"The Forge 15 pairs a 16GB GPU with a 240Hz QHD panel and an advanced thermal stack: liquid metal on the CPU, anticonvection fins on the GPU.",
			"A per-key RGB keyboard with south-facing LEDs keeps wrist rests clear, and the 2.5 GbE port plus Wi-Fi 7 keep latency honest.",
		},
		PriceCents: 189900, Stock: 2, Threshold: 5, // low stock demo
		Rating: 4.5, Reviews: 528, Glyph: "laptop",
		Specs: []seedSpec{
			{"CPU", "8-core, 5.3 GHz boost"},
			{"GPU", "16 GB GDDR6, 175 W TGP"},
			{"Memory", "32 GB DDR5-5600"},
			{"Display", "15.6\" QHD 240Hz, 3 ms"},
			{"Networking", "2.5 GbE, Wi-Fi 7"},
		},
	},
	{
		Slug: "aureus-studio-14-creator", SKU: "AUR-ST14-BLU", Name: "Aureus Studio 14 Creator",
		Brand: "Aureus", Category: "laptops",
		Summary: "Colour-accurate 14-inch laptop with SD reader, full-size ports and a 3K OLED.",
		Prose: []string{
			"A 3K OLED panel covers 99% of DCI-P3 and 100% of sRGB with a hardware calibration switch on the lid. Creators can soft-calibrate to a reference monitor over USB-C.",
			"Despite the 14.9mm chassis, Studio 14 keeps an SD Express reader, HDMI 2.1 and three USB-C ports - no dongles in the camera bag.",
		},
		PriceCents: 169900, Stock: 0, Threshold: 4, // out of stock demo
		Rating: 4.7, Reviews: 201, Draft: true, Glyph: "laptop",
		Specs: []seedSpec{
			{"CPU", "10-core, 4.9 GHz boost"},
			{"GPU", "8 GB GDDR6 discrete"},
			{"Memory", "32 GB LPDDR5X"},
			{"Display", "14.5\" 3K OLED, hardware calibrated"},
			{"Ports", "3x USB-C, HDMI 2.1, SD Express"},
		},
	},
	// ---- Phones --------------------------------------------------------
	{
		Slug: "lumina-nova-5", SKU: "LMN-NV5-BLK", Name: "Lumina Nova 5",
		Brand: "Lumina", Category: "phones",
		Summary: "Flagship 6.2-inch phone with a triple camera system and two-day battery.",
		Prose: []string{
			"The Nova 5's 50MP main sensor gobbles low light for breakfast, while the 5x periscope keeps distant subjects crisp. Computational HDR blends nine exposures without the plastic look.",
			"A 5,000 mAh silicon-carbon battery lasts a full workweek of standby; 80W wired charging refills to 60% in fifteen minutes.",
		},
		PriceCents: 99900, Stock: 74, Threshold: 12,
		Rating: 4.7, Reviews: 3042, Featured: true, Glyph: "phone",
		Specs: []seedSpec{
			{"Display", "6.2\" LTPO OLED, 1-120Hz"},
			{"Camera", "50 MP + 12 MP UW + 10 MP 5x"},
			{"Battery", "5,000 mAh, 80 W wired"},
			{"Water resistance", "IP68"},
			{"Storage", "256 GB"},
		},
	},
	{
		Slug: "lumina-nova-5-pro", SKU: "LMN-NV5P-TIT", Name: "Lumina Nova 5 Pro",
		Brand: "Lumina", Category: "phones",
		Summary: "Pro-grade Nova with a titanium frame, 1-inch main sensor and satellite SOS.",
		Prose: []string{
			"A 1-inch type sensor and a variable f/1.4-f/4.0 aperture give the Nova 5 Pro real depth-of-field control, plus astro mode that stacks 30-second exposures handheld.",
			"The grade-5 titanium frame survives 1.8m drops, and Emergency SOS via satellite works where no cell signal exists.",
		},
		PriceCents: 129900, Stock: 38, Threshold: 8,
		Rating: 4.8, Reviews: 1177, Glyph: "phone",
		Specs: []seedSpec{
			{"Display", "6.7\" LTPO OLED, 2600 nits peak"},
			{"Camera", "50 MP 1\" f/1.4 variable + 48 MP UW + 48 MP 10x"},
			{"Battery", "5,400 mAh, 100 W wired"},
			{"Frame", "Grade-5 titanium"},
			{"Special", "Satellite SOS"},
		},
	},
	{
		Slug: "nordmark-edge-5g", SKU: "NRD-EDG5-Gry", Name: "Nordmark Edge 5G",
		Brand: "Nordmark", Category: "phones",
		Summary: "Mid-range 5G phone with a clean software experience and 5,500 mAh battery.",
		Prose: []string{
			"The Edge 5G runs a bloat-free build with monthly security patches for five years. No ads, no bloat, no dark patterns in setup.",
			"A 5,500 mAh battery and 45W charging cover two days of moderate use; the 120Hz LCD stays legible in direct sun.",
		},
		PriceCents: 64900, Stock: 96, Threshold: 15,
		Rating: 4.4, Reviews: 1866, Glyph: "phone",
		Specs: []seedSpec{
			{"Display", "6.5\" LCD 120Hz"},
			{"Camera", "50 MP OIS + 8 MP UW"},
			{"Battery", "5,500 mAh, 45 W"},
			{"Updates", "5 years security"},
		},
	},
	{
		Slug: "kite-pixel-one", SKU: "KTP-PX1-MNT", Name: "Kite Pixel One",
		Brand: "Kite", Category: "phones",
		Summary: "Compact phone with a flagship camera at a mid-range price.",
		Prose: []string{
			"The Pixel One drops flagship computational photography into a 6.1-inch body: night sight, magic eraser and voice focus all run on-device.",
			"Seven years of updates make it the rare phone you can buy once and keep.",
		},
		PriceCents: 49900, CompareAt: p64(54900), Stock: 3, Threshold: 10, // low stock demo
		Rating: 4.5, Reviews: 2455, Glyph: "phone",
		Specs: []seedSpec{
			{"Display", "6.1\" OLED 90Hz"},
			{"Camera", "50 MP + 13 MP UW"},
			{"Battery", "4,600 mAh, 30 W"},
			{"Updates", "7 years"},
		},
	},
	{
		Slug: "lumina-nova-mini", SKU: "LMN-NVM-PRP", Name: "Lumina Nova Mini",
		Brand: "Lumina", Category: "phones",
		Summary: "Small flagship: a 5.8-inch phone with the full Nova camera system.",
		Prose: []string{
			"Nova Mini keeps the flagship sensor, the 5x periscope and wireless charging in a body that works one-handed. Rare, and deliberately so.",
			"The 3,900 mAh battery sips from an LTPO panel that idles at 1Hz.",
		},
		PriceCents: 74900, Stock: 1, Threshold: 6,
		Rating: 4.6, Reviews: 843, Draft: true, Glyph: "phone",
		Specs: []seedSpec{
			{"Display", "5.8\" LTPO OLED"},
			{"Camera", "50 MP + 12 MP UW + 8 MP 3x"},
			{"Battery", "3,900 mAh"},
			{"Weight", "158 g"},
		},
	},
	// ---- Displays ------------------------------------------------------
	{
		Slug: "panovista-ultrawide-34", SKU: "PNV-UW34-BLK", Name: "Panovista Ultrawide 34 QHD",
		Brand: "Panovista", Category: "displays",
		Summary: "34-inch curved ultrawide with 175Hz refresh and factory colour calibration.",
		Prose: []string{
			"The 21:9 curve wraps 1,440p of workspace around your peripherals. A built-in KVM switches control between two computers with one mouse.",
			"Every panel ships with a per-unit calibration report: Delta-E < 2 across the gamut, 10-bit, 175Hz.",
		},
		PriceCents: 79900, Stock: 21, Threshold: 5,
		Rating: 4.6, Reviews: 664, Featured: true, Glyph: "ultrawide",
		Specs: []seedSpec{
			{"Panel", "34\" QHD curved 1000R"},
			{"Refresh", "175 Hz, Adaptive Sync"},
			{"Colour", "98% DCI-P3, 10-bit"},
			{"Connectivity", "USB-C 90 W, 2x HDMI 2.1, KVM"},
		},
	},
	{
		Slug: "panovista-studio-5k-27", SKU: "PNV-S5K27-WHT", Name: "Panovista Studio 5K 27",
		Brand: "Panovista", Category: "displays",
		Summary: "27-inch 5K reference display with 99% DCI-P3 and hardware calibration.",
		Prose: []string{
			"218 pixels per inch makes text razor-sharp and Retina-scaled UIs pristine. The stand adjusts in every axis and the cable holster hides a single USB-C connection.",
			"Hardware LUT calibration writes correction curves into the panel itself, so colour stays true for years, not months.",
		},
		PriceCents: 109900, Stock: 8, Threshold: 3,
		Rating: 4.8, Reviews: 297, Glyph: "monitor",
		Specs: []seedSpec{
			{"Panel", "27\" 5K IPS Black"},
			{"Colour", "99% DCI-P3, hardware LUT"},
			{"Brightness", "600 nits, DisplayHDR 600"},
			{"Connectivity", "USB-C 96 W, daisy-chain"},
		},
	},
	{
		Slug: "lumen-grid-27-165", SKU: "LMG-G27-BLK", Name: "Lumen Grid 27 165Hz",
		Brand: "Lumen Grid", Category: "displays",
		Summary: "Fast IPS gaming monitor with 1ms response and crosshair overlays.",
		Prose: []string{
			"A tuned overdrive pipeline delivers 1ms GtG without overshoot inverse ghosting - verified, not marketed. ELNB backlight dimming reduces eye strain in dark scenes.",
			"The built-in console mode drops latency further for HDMI 2.1 inputs on current-gen consoles.",
		},
		PriceCents: 39900, Stock: 47, Threshold: 8,
		Rating: 4.5, Reviews: 1129, Glyph: "monitor",
		Specs: []seedSpec{
			{"Panel", "27\" Fast IPS 1440p"},
			{"Refresh", "165 Hz, 1 ms GtG"},
			{"Ports", "2x HDMI 2.1, DisplayPort 1.4"},
			{"Extras", "Console mode, ELNB dimming"},
		},
	},
	{
		Slug: "panovista-portable-156", SKU: "PNV-P156-SLV", Name: "Panovista Portable 15.6 Display",
		Brand: "Panovista", Category: "displays",
		Summary: "1.2kg aluminium portable monitor with USB-C single-cable operation.",
		Prose: []string{
			"A magnetic folio doubles as a stand; one USB-C cable carries video and power from laptop, phone or Steam Deck. The matte coating kills café-window glare.",
			"At 550 grams it rides in a laptop sleeve without complaint.",
		},
		PriceCents: 32900, Stock: 33, Threshold: 6,
		Rating: 4.3, Reviews: 441, Glyph: "monitor",
		Specs: []seedSpec{
			{"Panel", "15.6\" FHD IPS matte"},
			{"Brightness", "400 nits"},
			{"Connectivity", "USB-C (DP Alt mode), mini-HDMI"},
			{"Weight", "550 g"},
		},
	},
	// ---- Wearables -------------------------------------------------------
	{
		Slug: "pulsecore-watch-s3", SKU: "PLC-WS3-MID", Name: "Pulsecore Watch S3",
		Brand: "Pulsecore", Category: "wearables",
		Summary: "Training-focused smartwatch with dual-band GPS and 14-day battery.",
		Prose: []string{
			"Dual-band GNSS locks onto a route in seconds, even between tall buildings. Training load,HRV status and race predictions turn raw data into decisions.",
			"The always-on AMOLED runs 14 days between charges; an hour of GPS-assisted climbing sips 2% per hour.",
		},
		PriceCents: 39900, Stock: 58, Threshold: 10,
		Rating: 4.7, Reviews: 1533, Featured: true, Glyph: "watch",
		Specs: []seedSpec{
			{"Display", "1.4\" AMOLED always-on"},
			{"Battery", "14 days smart, 42 h GPS"},
			{"GPS", "Dual-band L1+L5"},
			{"Sensors", "HR, SpO2, skin temp, altimeter"},
			{"Water resistance", "10 ATM"},
		},
	},
	{
		Slug: "pulsecore-band-lite", SKU: "PLC-BDL-BLU", Name: "Pulsecore Band Lite",
		Brand: "Pulsecore", Category: "wearables",
		Summary: "Featherweight fitness band with sleep staging and 21-day battery.",
		Prose: []string{
			"At 21 grams the Band Lite is the watch you forget to take off - including in the shower, which is exactly the point for habit-forming tracking.",
			"Sleep staging, naps and heart-rate variability sync overnight; the 21-day battery means charging becomes a monthly ritual.",
		},
		PriceCents: 7900, Stock: 140, Threshold: 25,
		Rating: 4.2, Reviews: 2870, Glyph: "band",
		Specs: []seedSpec{
			{"Display", "1.1\" AMOLED"},
			{"Battery", "21 days"},
			{"Weight", "21 g"},
			{"Water resistance", "5 ATM"},
		},
	},
	{
		Slug: "vestra-ring-one", SKU: "VST-RNG1-STE", Name: "Vestra Ring One",
		Brand: "Vestra", Category: "wearables",
		Summary: "Titanium smart ring with recovery scoring and touchless gesture control.",
		Prose: []string{
			"A 4-gram titanium shell hides a photoplethysmograph, skin temperature thermistor and a 3D accelerometer. Nightly recovery scores correlate with lab-grade HRV benchmarks.",
			"Pinch-to-control gestures work with phones and laptops - silence a meeting request without touching anything.",
		},
		PriceCents: 29900, Stock: 5, Threshold: 8,
		Rating: 4.4, Reviews: 618, Glyph: "ring",
		Specs: []seedSpec{
			{"Material", "Grade-2 titanium"},
			{"Battery", "8 days"},
			{"Sensors", "HR, SpO2, skin temp"},
			{"Water resistance", "10 ATM"},
		},
	},
	{
		Slug: "vestra-watch-titan-lte", SKU: "VST-WTL-GLD", Name: "Vestra Watch Titan LTE",
		Brand: "Vestra", Category: "wearables",
		Summary: "Luxury smartwatch with sapphire glass, LTE and a 100-hour power saver mode.",
		Prose: []string{
			"A sapphire face, ceramic back and titanium bezel over a full smartwatch platform: LTE calls, offline maps and a 100-hour power mode that still tracks the essentials.",
			"The rotating bezel steps zoom and menus with machined, unmistakable clicks.",
		},
		PriceCents: 54900, Stock: 19, Threshold: 4,
		Rating: 4.5, Reviews: 342, Glyph: "watch",
		Specs: []seedSpec{
			{"Case", "45 mm titanium, sapphire crystal"},
			{"Connectivity", "LTE, Wi-Fi 6, BT 5.3"},
			{"Battery", "3 days smart, 100 h saver"},
			{"OS", "WearOS compatible"},
		},
	},
	// ---- Accessories -------------------------------------------------------
	{
		Slug: "voltway-gan-140w-charger", SKU: "VWY-GN140-BLK", Name: "Voltway 140W GaN Charger",
		Brand: "Voltway", Category: "accessories",
		Summary: "Four-port GaN charger that fast-charges a laptop and three devices at once.",
		Prose: []string{
			"140W USB-C PD 3.1 runs full-speed laptops; two more C ports and an A port share the remaining budget intelligently. GaN internals keep it 40% smaller than laptop bricks.",
			"Folding prongs and a swappable EU/UK/AU face make it a genuine travel companion.",
		},
		PriceCents: 7900, Stock: 210, Threshold: 30,
		Rating: 4.8, Reviews: 4201, Glyph: "charger",
		Specs: []seedSpec{
			{"Output", "140 W total, PD 3.1"},
			{"Ports", "3x USB-C, 1x USB-A"},
			{"Tech", "GaN II"},
			{"Plugs", "Interchangeable EU/UK/AU"},
		},
	},
	{
		Slug: "cablecraft-thunderbolt-4-1m", SKU: "CBC-TB4-1M", Name: "Cablecraft Thunderbolt 4 Cable 1m",
		Brand: "Cablecraft", Category: "accessories",
		Summary: "Certified 40Gbps Thunderbolt 4 cable rated for 100W charging and 8K video.",
		Prose: []string{
			"Intel-certified at 40 Gbps, 100W and 8K60 - and braided to survive being stepped on. The laser-etched strain relief outlives the port it connects.",
		},
		PriceCents: 4900, Stock: 320, Threshold: 40,
		Rating: 4.6, Reviews: 1902, Glyph: "cable",
		Specs: []seedSpec{
			{"Speed", "40 Gbps"},
			{"Power", "100 W PD"},
			{"Video", "8K60 / 4K240"},
			{"Length", "1 m braided"},
		},
	},
	{
		Slug: "voltway-hub-8in1", SKU: "VWY-HB8-GRY", Name: "Voltway 8-in-1 USB-C Hub",
		Brand: "Voltway", Category: "accessories",
		Summary: "Aluminium hub with dual 4K outputs, 100W passthrough and SD readers.",
		Prose: []string{
			"Dual HDMI drives two 4K60 displays from a single laptop port. The 100W passthrough keeps the host charged at full speed while everything else runs.",
			"A machined aluminium body doubles as a heatsink - the hub stays cool even when all eight ports are busy.",
		},
		PriceCents: 8900, Stock: 3, Threshold: 12, // low stock demo
		Rating: 4.4, Reviews: 1287, Glyph: "hub",
		Specs: []seedSpec{
			{"Video", "2x HDMI 4K60"},
			{"Data", "3x USB-A 5Gbps, 1x USB-C data"},
			{"Cards", "SD / microSD UHS-II"},
			{"Power", "100 W passthrough"},
		},
	},
	{
		Slug: "gripshift-mx-wireless-mouse", SKU: "GRS-MXM-BLK", Name: "Gripshift MX Wireless Mouse",
		Brand: "Gripshift", Category: "accessories",
		Summary: "Ergonomic wireless mouse with a 70-day battery and silent switches.",
		Prose: []string{
			"A thumb rest, adjustable weights and an MCP-validated sensor make the MX a precision tool that happens to connect wirelessly. Silent switches keep open offices sane.",
			"Flow scrolling crosses between three paired machines without re-pairing.",
		},
		PriceCents: 6900, Stock: 88, Threshold: 15,
		Rating: 4.5, Reviews: 2033, Glyph: "mouse",
		Specs: []seedSpec{
			{"Sensor", "30,000 DPI optical"},
			{"Battery", "70 days"},
			{"Connectivity", "2.4 GHz + BT"},
			{"Switches", "Silent 100M clicks"},
		},
	},
	{
		Slug: "gripshift-kb-tkl-rgb", SKU: "GRS-KBT-RGB", Name: "Gripshift Keyboard TKL RGB",
		Brand: "Gripshift", Category: "accessories",
		Summary: "Hot-swap tenkeyless mechanical keyboard with gasket mount and tri-mode connectivity.",
		Prose: []string{
			"A gasket-mounted plate and five layers of dampening give the TKL a deep, clean sound straight out of the box. Hot-swap sockets accept any MX-style switch.",
			"Tri-mode connectivity (USB-C, 2.4 GHz, Bluetooth) with per-key RGB and an aluminium knob that actually feels machined.",
		},
		PriceCents: 12900, Stock: 61, Threshold: 10,
		Rating: 4.7, Reviews: 977, Glyph: "keyboard",
		Specs: []seedSpec{
			{"Layout", "Tenkeyless, hot-swap"},
			{"Switches", "Linear 45 g, pre-lubed"},
			{"Connectivity", "USB-C, 2.4 GHz, BT 5.2"},
			{"Battery", "120 h"},
		},
	},
	{
		Slug: "nordmark-atlas-sleeve", SKU: "NRD-ATS-14-BLK", Name: "Nordmark Atlas Laptop Sleeve 14",
		Brand: "Nordmark", Category: "accessories",
		Summary: "Recycled-ballistic nylon sleeve with a magnetic lid and waterproof base.",
		Prose: []string{
			"Cut from recycled ballistic nylon with a sealed waterproof base, the Atlas drops a 14-inch laptop into a compartment lined with 3mm foam.",
			"The magnetic lid opens one-handed; a hidden AirTag pocket keeps the sleeve findable.",
		},
		PriceCents: 5900, Stock: 112, Threshold: 20,
		Rating: 4.6, Reviews: 764, Glyph: "bag",
		Specs: []seedSpec{
			{"Fits", "Up to 14-inch laptops"},
			{"Material", "Recycled ballistic nylon"},
			{"Protection", "3 mm foam, waterproof base"},
		},
	},
}
