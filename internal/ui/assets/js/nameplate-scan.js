// "Scan the nameplate" on the add-a-machine form.
//
// The photo is redrawn at a sensible size before it is sent. A phone photo is
// several megabytes and the reader wants far fewer pixels, and redrawing also
// turns an iPhone's HEIC into JPEG and drops the location stored in the file.
document.addEventListener('alpine:init', () => {
  const LONG_EDGE = 1600;

  const shrink = async (file) => {
    const url = URL.createObjectURL(file);
    try {
      const img = new Image();
      img.src = url;
      await img.decode();
      const scale = Math.min(1, LONG_EDGE / Math.max(img.naturalWidth, img.naturalHeight));
      const canvas = document.createElement('canvas');
      canvas.width = Math.round(img.naturalWidth * scale);
      canvas.height = Math.round(img.naturalHeight * scale);
      canvas.getContext('2d').drawImage(img, 0, 0, canvas.width, canvas.height);
      return await new Promise((resolve, reject) =>
        canvas.toBlob((b) => (b ? resolve(b) : reject(new Error('no image'))), 'image/jpeg', 0.85));
    } finally {
      URL.revokeObjectURL(url);
    }
  };

  Alpine.data('nameplateScan', () => ({
    busy: false,
    message: '',
    failed: false,

    async scan(event) {
      const file = event.target.files[0];
      event.target.value = '';
      if (!file) return;
      this.busy = true;
      this.failed = false;
      this.message = 'Reading the nameplate…';
      try {
        const body = new FormData();
        body.append('photo', await shrink(file), 'nameplate.jpg');
        const res = await fetch('/admin/service/equipment/scan', { method: 'POST', body });
        const data = await res.json();
        if (!res.ok) throw new Error(data.error);
        this.fill(data);
      } catch (err) {
        this.failed = true;
        // Errors this page raised itself carry no sentence worth showing.
        this.message = err.name === 'Error' && err.message && err.message !== 'undefined'
          ? err.message
          : 'That photo could not be read. Try again, or type the details in.';
      } finally {
        this.busy = false;
      }
    },

    // Only what was read is written, so a second photo of a different label
    // adds to the first and never blanks something already typed.
    fill(data) {
      const missing = [];
      for (const [id, label] of [['make', 'make'], ['model', 'model'], ['serial_number', 'serial number']]) {
        if (data[id]) document.getElementById(id).value = data[id];
        else if (!document.getElementById(id).value) missing.push(label);
      }
      if (data.category) document.getElementById('category').value = data.category;
      if (data.photo_key) document.getElementById('nameplate_photo_key').value = data.photo_key;
      this.message = 'Filled in below. Check it against the plate before you save.';
      if (missing.length) this.message += ' Could not read the ' + missing.join(' or ') + '.';
    },
  }));
});
