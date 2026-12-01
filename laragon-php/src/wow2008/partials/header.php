<?php
namespace Wow2008;
/**
 * Header band: the WoWCensus wordmark and an edition picker
 * in the search box's place. Vars: $source (?string)
 */
?>
<!-- ======= Header band ======= -->
<div class="header">
  <div class="inner">
    <a class="logo" href="<?= e(url()) ?>" aria-label="WoWCensus home">
      <img src="<?= e(asset('logo-wowcensus.png')) ?>" alt="" width="480" height="191">
    </a>
    <div class="header-ad">
      <!-- top -->
      <ins class="adsbygoogle"
           style="display:inline-block;width:600px;height:50px"
           data-ad-client="ca-pub-4396914692724371"
           data-ad-slot="6240878127"></ins>
      <script>
        if (matchMedia('(min-width:901px)').matches) (adsbygoogle = window.adsbygoogle || []).push({});
      </script>
    </div>
    <form class="search" action="/" onsubmit="if(this.edition.value)location.href=this.edition.value;return false">
      <label class="w8-pick" for="w8-edition">Edition</label>
      <select id="w8-edition" name="edition" aria-label="Edition" onchange="if(this.value)location.href=this.value">
<?php if ($source === null): ?>
        <option value="" selected disabled>Choose edition…</option>
<?php endif; ?>
<?php foreach (\EDITIONS as $key => $ed): ?>
<?php if ($key === 'classic-beta' && $source !== $key) continue; ?>
        <option value="<?= e(url('census', $key)) ?>"<?= $key === $source ? ' selected' : '' ?>><?= e(edition_name($key)) ?></option>
<?php endforeach; ?>
      </select>
      <button class="btn-red" type="submit">Go</button>
    </form>
  </div>
</div>
