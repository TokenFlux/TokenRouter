// creative.ts supplies English text for image creation, editing, canvas
// controls, and run history. Prompts, selection guidance, generation parameters,
// and local-data messages describe the creative workspace states so its controls
// and validation errors share consistent wording.

export default {
  creative: {
    title: 'Creative Studio',
    description: 'Generate and edit images with AI models; assets stay in this browser only.',
    panel: {
      outputFormat: 'Output format',
      outputCompression: 'Compression (0-100)',
      outputCompressionPlaceholder: 'Default',
      frameCount: 'Frame count',
      frameDuration: 'Frame delay (ms)',
      model: 'Model',
      // Image selection guidance shared with generation validation when no reference image is selected.
      selectImageHint: 'Select an image on the canvas before generating.',
      // Inpaint guidance describes selecting an image and painting its redraw area.
      maskHint:
        'Select an image on the canvas first, then paint the area to redraw with the brush.',
      imageSize: 'Image size',
      quickDimensions: 'Dimensions and presets',
      customWidth: 'Width (px)',
      customHeight: 'Height (px)',
      swapDimensions: 'Swap width and height',
      aspectRatio: 'Aspect ratio',
      quality: 'Quality',
      complexity: 'Complexity',
      background: 'Background',
      jpegOpaqueOnly: 'JPEG does not support transparent backgrounds.',
      gifOpaqueOnly: 'GIF does not support transparent backgrounds.',
      style: 'Style',
      inputFidelity: 'Reference fidelity',
      thinkingLevel: 'Thinking level',
      estimatedCost: '{cost} / image',
      estimatedCostPerRun: '{cost} / run',
      estimatedCostTotal: '{cost}',
      estimatedCostToken: 'Est. ~{cost}',
      tokenPricingNote:
        'We temporarily reserve the estimated cost on submission and settle the difference based on actual usage.',
      tokenAutoNote: 'Automatic size or quality may increase or decrease the final cost.',
      tokenGifNote: 'GIF estimates multiply the cost per frame by the requested frame count.',
      estimateUnavailable: 'Estimate unavailable. Refresh to retry.',
      tokenRatesSummary: 'Text in {input}/M · Image in {imageInput}/M · Image out {imageOutput}/M',
      dimensionBounds: {
        invalid_number: 'Enter positive integer pixel dimensions.',
        step_mismatch: 'Width and height must be multiples of {step} px.',
        width_out_of_range: 'Width must be between {min} and {max} px.',
        height_out_of_range: 'Height must be between {min} and {max} px.',
        min_pixels:
          'Total pixel area must be at least {min} ({square} × {square} minimum for 1:1).',
        max_pixels: 'Total pixel area cannot exceed {max}.',
        aspect_ratio: 'Aspect ratio cannot exceed {max}:1.',
      },
      uploadSource: 'Upload image',
      promptPlaceholder: 'Describe the image you want to create...',
      // Separate empty states describe an administrator-disabled studio and groups lacking image generation.
      studioDisabled:
        'Creative Studio is disabled. Please contact your administrator to enable it.',
      noModelsAvailable:
        'No image generation models are available. Please ask your administrator to configure a group with image generation enabled.',
    },
    composer: {
      send: 'Send',
      model: 'Model',
      params: 'Params',
      operation: 'Operation',
      selectModel: 'Select a model',
      selectModelFirst: 'Select a model first.',
      autoRatio: 'Auto ratio',
      autoSize: 'Auto size',
      viewRunDetails: 'Details',
      dismissStatus: 'Dismiss',
    },
    empty: {
      title: 'Start with a description',
      description: 'Type a prompt below to generate an image, or upload one to edit or inpaint it.',
      upload: 'Upload image',
      examples: {
        poster: {
          label: 'Retro travel poster',
          prompt:
            'A 1970s retro travel poster of a seaside town at sunset, warm orange tones, grainy paper texture, large sans-serif title',
        },
        product: {
          label: 'Product shot',
          prompt:
            'Studio product shot of a frosted glass perfume bottle on a light gray background, soft side lighting, subtle reflections, simple composition',
        },
        illustration: {
          label: 'Flat illustration',
          prompt:
            'An orange cat reading a book by the window, flat illustration style, muted colors, indoor plants, afternoon sunlight',
        },
      },
    },
    operations: {
      generate: 'Generate',
      edit: 'Edit',
      inpaint: 'Inpaint',
    },
    operationsDesc: {
      generate: 'Generate an image from the prompt alone',
      edit: 'Edit using the selected canvas image as reference',
      inpaint: 'Paint over the selected image to redraw that area',
    },
    aspects: {
      '1x1': '1:1',
      '4x3': '4:3',
      '3x4': '3:4',
      '16x9': '16:9',
      '9x16': '9:16',
    },
    // Quality labels correspond to the generation quality values exposed by model settings.
    qualities: {
      xhigh: 'Extra high',
      max: 'Maximum',
      low: 'Low',
      medium: 'Medium',
      high: 'High',
      auto: 'Auto',
      standard: 'Standard',
      hd: 'HD',
    },
    complexities: {
      low: 'Low',
      medium: 'Medium',
      high: 'High',
    },
    backgrounds: {
      auto: 'Auto',
      opaque: 'Opaque',
      transparent: 'Transparent',
    },
    styles: {
      vivid: 'Vivid',
      natural: 'Natural',
    },
    inputFidelities: {
      low: 'Low',
      high: 'High',
    },
    thinkingLevels: {
      none: 'None',
      minimal: 'Minimal',
      low: 'Low',
      medium: 'Medium',
      high: 'High',
      xhigh: 'Extra high',
      max: 'Maximum',
    },
    canvas: {
      playGIF: 'Play GIF',
      stopGIF: 'Stop GIF',
      gifReadOnly: 'GIF outputs can be previewed and downloaded. Use a still image for editing.',
      brushSize: 'Brush size',
      shapeRound: 'Round stroke',
      shapeSquare: 'Square stroke',
      // Box selection labels identify selection of canvas objects.
      boxSelect: 'Select by dragging a box',
      // Painting controls distinguish drawing from pausing to pan or select another image.
      paintToggleOn: 'Start painting',
      paintToggleOff: 'Pause painting to pan',
      // Undo reverses the newest retained mask operation, including clearing
      // all strokes.
      undoMask: 'Undo last stroke',
      clearMask: 'Clear all paint',
      downloadSelected: 'Download selected image',
      removeSelected: 'Remove selected image',
      reset: 'Clear canvas',
      backToDashboard: 'Back to dashboard',
      settings: 'Settings',
      // Inpaint selection guidance appears before an image is selected.
      inpaintPickHint: 'Click an image on the canvas, then paint the area to redraw',
      // Reference selection guidance describes clicking an image or selecting several with a box.
      editPickHint: 'Tap an image as reference, or drag a box to select multiple images',
      // Mask guidance identifies the painted area sent for redrawing.
      maskPaintHint: 'Paint over the area to redraw. The purple strokes are sent as the mask.',
    },
    result: {
      actualCost: 'Actual cost: {cost}',
      estimatedUsage: 'Billed using estimated usage',
      tokenUsage: 'In {input} · Out {output} tokens',
      downloading: 'Downloading image',
      missing: 'Missing',
    },
    history: {
      noOutputs: 'No output images',
      title: 'History',
      elapsed: 'Elapsed {time}',
      toggle: 'Toggle run history',
      empty: 'No creative runs yet.',
      importToCanvas: 'Send to canvas',
      download: 'Download',
      copyPrompt: 'Copy prompt',
      promptCopied: 'Prompt copied',
      reuseParams: 'Use in composer',
      // Prompt availability refers to history stored by the submitting browser.
      promptUnavailable: 'This browser has no prompt saved for this run.',
      // Short parameter labels fit the history sidebar.
      params: {
        group: 'Group',
        size: 'Size',
        ratio: 'Ratio',
        compression: 'Compression',
        complexity: 'Complexity',
        style: 'Style',
        fidelity: 'Fidelity',
        thinking: 'Thinking',
        references: 'References',
        count: 'Images',
        tokens: 'Tokens',
      },
      clearData: 'Clear local creative data',
      clearSuccess: 'Local creative data cleared.',
      confirmClearTitle: 'Clear local creative data?',
      confirmClearMessage:
        'This permanently deletes locally stored source images, masks, results, canvas scenes, creative drafts and run prompts, and resets this browser workspace. Older history will be hidden from this browser (task metadata remains on the server), and new runs will use a new workspace. Images already generated cannot be recovered. Your account balance stays the same.',
    },
    status: {
      queued: 'Queued',
      running: 'Running',
      provider_succeeded: 'Awaiting settlement',
      settlement_pending: 'Settling',
      release_pending: 'Releasing hold',
      succeeded: 'Succeeded',
      failed: 'Failed',
      cancelled: 'Cancelled',
      result_lost: 'Result lost',
      submitting: 'Submitting',
    },
    diagnostics: {
      defaultTitle: 'Generation failed',
      defaultHint: 'No charge was applied. Check your settings or try again.',
      editInComposer: 'Edit in composer',
      codes: {
        CONTENT_POLICY_BLOCKED: {
          title: 'Blocked by safety policy',
          hint: 'Revise the prompt or replace reference images to avoid restricted themes, violence, nudity, or real-person likenesses.',
        },
        COPYRIGHT_OR_RECITATION_BLOCKED: {
          title: 'Blocked by copyright check',
          hint: 'Describe original subjects and avoid naming copyrighted characters, artworks, or trademarks.',
        },
        MODEL_NO_IMAGE_RETURNED: {
          title: 'Model returned text without an image',
          hint: 'Make the visual description more concrete with explicit subject, composition, and lighting details.',
        },
        UNSUPPORTED_IMAGE_INPUT: {
          title: 'Unsupported input image',
          hint: 'Use valid PNG, JPEG, or WebP images with dimensions and aspect ratios supported by this model.',
        },
        INVALID_REQUEST_PARAMS: {
          title: 'Parameters rejected by model',
          hint: 'Try a standard preset size or default format settings for this model.',
        },
        RATE_LIMITED: {
          title: 'Channel rate limited',
          hint: 'The model channel is busy right now. No charge was applied; wait a moment and try again.',
        },
        UPSTREAM_UNAVAILABLE: {
          title: 'Upstream service unavailable',
          hint: 'The upstream provider timed out or returned an error. Your reserved credit was released; retry shortly or pick another model.',
        },
        IMAGE_DOWNLOAD_FAILED: {
          title: 'Failed to retrieve generated image',
          hint: 'The upstream image URL could not be downloaded. No charge was applied; submit the task again.',
        },
        IMAGE_RESPONSE_TOO_LARGE: {
          title: 'Image response exceeds the platform limit',
          hint: 'No charge was applied. Choose a lower resolution or a supported compressed format.',
        },
        IMAGE_OUTPUT_TOO_LARGE: {
          title: 'Generated image file is too large',
          hint: 'The file exceeds the single-image limit. No charge was applied. Try a lower resolution or a compressed format.',
        },
        INVALID_IMAGE_RESPONSE: {
          title: 'Invalid upstream image response',
          hint: 'The service could not read the image result. No charge was applied. Contact an administrator if this persists.',
        },
        INVALID_IMAGE_OUTPUT: {
          title: 'Corrupted image response',
          hint: 'The returned image data failed format verification. No charge was applied; please retry.',
        },
        RESULT_EXPIRED: {
          title: 'Temporary result expired',
          hint: 'The generated image expired before this browser saved it, and the server does not retain permanent copies.',
        },
      },
    },
    cropper: {
      title: 'Crop image',
      hint: 'Drag to adjust the crop area. The cropped image is stored only in this browser.',
      confirm: 'Apply crop',
      skip: 'Skip cropping',
    },
    error: {
      playGIFFailed: 'Could not play this GIF. Please try again.',
      loadModelsFailed: 'Failed to load creative models. Please try again later.',
      noModel: 'Please select a model first.',
      operationNotSupported: 'The selected model does not support this operation.',
      promptTooLong: 'Prompt exceeds the server limit.',
      assetTooLarge: 'The image exceeds the server size or format limit.',
      sourceRequired: 'Edit and inpaint operations require at least one source image.',
      maskRequired:
        'Inpaint requires a mask. Select an image and paint the area with the brush first.',
      referenceLimit: 'This model supports at most {max} reference images.',
      unsupportedTokenPricing:
        'Grok Imagine requires per-image or per-request pricing. Select another model or contact the administrator.',
      submitFailed: 'Failed to submit the creative run. Please retry.',
      historyFailed: 'Failed to load run history. Check this browser storage permission and retry.',
      workspaceUnavailable:
        'This browser workspace is unavailable. Allow local storage for this site and retry.',
      clearFailed: 'Failed to clear local data.',
      loadImageFailed: 'Failed to load the image.',
      quotaExceeded: 'Local storage is full. Please download your assets before continuing.',
      dropInvalid: 'The dropped history image could not be recognized.',
      dropUnsupported: 'Only PNG, JPEG, or WebP images are supported.',
      dropHistoryUnavailable: 'This history image is no longer available in this browser.',
    },
  },
}
