<?php
namespace Wow2008;
/**
 * Page banner (stands in for the 2008 site's Flash banner). See DESIGN.md, "Banners and artwork".
 *
 * Props:
 *   art             name of a painted banner, with SVG fallback for no-data; an image URL (starting with /)
 *                   is drawn cropped to the banner; 'none' draws no picture
 *   title           large title
 *   subtitle        small uppercase line under the title
 *   subtitle_color  optional CSS color for the subtitle
 *   stamp           optional text for the dark date box (top right)
 *   stamp_id        optional id for the date box, when a page script fills it in
 *   seen            optional seen_activity() result, drawn bottom right (components/seen.php)
 *   icon            optional icon URL, drawn before the title
 *   intro           optional description under the subtitle
 *   tools           optional raw HTML (a picker), drawn top right
 *   overlay         optional raw HTML (a stats strip), drawn bottom right
 */
// Echo the rotating image banners used by the original site's Flash-era headers.
// Every one is an in-game screenshot.
$paintedBanners = ['molten-core', 'moonbrook', 'lava-dragon', 'uldaman-1', 'uldaman-2', 'orgrimmar', 'theramore', 'blackrock-depths-1'];
// Section pages that show the shared rotation (their SVG art is only the no-data fallback).
$rotationPages = ['census', 'realms', 'auction-house', 'guilds', 'geography', 'talents', 'gear'];
// Pages with an image of their own always show it.
$fixedBanners = ['contact', 'deadmines-1', 'stratholme-living-1'];
// Pages with their own set rotate within it (banner-<name>.webp).
$bannerSets = [
  'dungeons' => ['dungeons-1', 'dungeons-2', 'dungeons-3', 'uldaman-1', 'uldaman-2', 'blackrock-depths-1'],
  'blackrock-depths' => ['blackrock-depths-1', '/wow2008/dungeons/blackrock-depths-card.webp'],
  'stratholme-living' => ['stratholme-living-1', '/wow2008/dungeons/stratholme-living-card.webp'],
  'uldaman' => ['uldaman-1', 'uldaman-2'],
  'ragefire-chasm' => ['dungeons-1', 'dungeons-2'],
  'dire-maul' => ['dungeons-3'],
  // Entries starting with / are image URLs, drawn cropped like an art URL.
  'deadmines' => ['deadmines-1', 'deadmines-2', 'deadmines-3', 'deadmines-4', '/wow2008/dungeons/the-deadmines-card.webp'],
];
$rotation = in_array($art, $fixedBanners, true) ? [$art]
  : ($bannerSets[$art] ?? (in_array($art, $paintedBanners, true) || in_array($art, $rotationPages, true) ? $paintedBanners : []));
$randomBanner = $rotation ? $rotation[random_int(0, count($rotation) - 1)] : null;
if ($randomBanner !== null && str_starts_with($randomBanner, '/')) { $art = $randomBanner; $randomBanner = null; }
// Pages are cached, so the browser picks again on each visit: [url, drawn cropped like an art URL].
$choices = count($rotation) > 1 ? array_map(fn($b) => str_starts_with($b, '/') ? [$b, 1] : [asset("banner-{$b}.webp"), 0], $rotation) : null;
?>
<div class="census-banner<?= !empty($intro) ? ' has-intro' : '' ?>">
<?php if (str_starts_with($art, '/')): ?>
<img class="banner-art banner-art-wide" src="<?= e($art) ?>" alt="" width="880" height="150"<?= $choices ? ' data-banners="' . e(json_encode($choices, JSON_UNESCAPED_SLASHES)) . '"' : '' ?>>
<?php elseif ($randomBanner !== null): ?>
<img class="banner-art" src="<?= e(asset("banner-{$randomBanner}.webp")) ?>" alt="" width="880" height="150"<?= $choices ? ' data-banners="' . e(json_encode($choices, JSON_UNESCAPED_SLASHES)) . '"' : '' ?>>
<?php endif; ?>
<?php if ($choices): ?>
<script>(function(i){try{var l=JSON.parse(i.getAttribute('data-banners')),c=l[Math.floor(Math.random()*l.length)];if(i.getAttribute('src')!==c[0]){i.src=c[0];i.classList.toggle('banner-art-wide',!!c[1]);}}catch(x){}})(document.currentScript.previousElementSibling);</script>
<?php endif; ?>
<?php if (str_starts_with($art, '/') || $randomBanner !== null): ?>
<?php elseif ($art === 'none'): ?>
<?php else: ?>
<?= render("art/banners/{$art}.php") ?>
<?php endif; ?>
<?php if (isset($stamp) || isset($stamp_id)): ?>
<div class="stamp"<?= isset($stamp_id) ? ' id="' . e($stamp_id) . '"' : '' ?>><?= e($stamp ?? '') ?></div>
<?php endif; ?>
<div class="t">
<h1><?php if (!empty($icon)): ?><img src="<?= e($icon) ?>" alt="" width="40" height="40" style="width:40px;height:40px;margin-right:12px;vertical-align:-7px;border:1px solid #b08a40;border-radius:4px;box-shadow:0 2px 6px #000"><?php endif; ?><?= e($title) ?></h1>
<div<?= isset($subtitle_color) ? ' style="color:' . e($subtitle_color) . '"' : '' ?>><?= e($subtitle) ?></div>
<?php if (!empty($intro)): ?>
<p class="intro"><?= e($intro) ?></p>
<?php endif; ?>
</div>
<?php if (!empty($tools)): ?>
<div class="banner-tools"><?= $tools ?></div>
<?php endif; ?>
<?php if (!empty($overlay)): ?>
<div class="banner-overlay"><?= $overlay ?></div>
<?php endif; ?>
<?php if (!empty($seen)): ?>
<?= component('seen', ['seen' => $seen]) ?>
<?php endif; ?>
</div>
