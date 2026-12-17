// creative.ts supplies Simplified Chinese text for image creation, editing,
// canvas controls, and run history. Prompts, selection guidance, generation
// parameters, and local-data messages describe the creative workspace states so
// its controls and validation errors share consistent wording.

export default {
  creative: {
    title: '创作台',
    description: '使用 AI 模型生成与编辑图片，素材仅保存在当前浏览器。',
    panel: {
      outputFormat: '输出格式',
      outputCompression: '输出压缩率（0-100）',
      outputCompressionPlaceholder: '默认',
      frameCount: '帧数',
      frameDuration: '每帧时长（毫秒）',
      model: '模型',
      // Image selection guidance shared with generation validation when no reference image is selected.
      selectImageHint: '请先在画布中选中一张图片，再开始生成。',
      // Inpaint guidance describes selecting an image and painting its redraw area.
      maskHint: '请先在画布中选中一张图片，然后用画笔涂抹要重绘的区域。',
      imageSize: '图片尺寸',
      quickDimensions: '尺寸与预设',
      customWidth: '宽度（px）',
      customHeight: '高度（px）',
      swapDimensions: '互换宽高',
      aspectRatio: '画面比例',
      quality: '画质',
      complexity: '复杂度',
      background: '背景',
      jpegOpaqueOnly: 'JPEG 不支持透明背景。',
      gifOpaqueOnly: 'GIF 不支持透明背景。',
      style: '画面风格',
      inputFidelity: '参考图保真度',
      thinkingLevel: '思考强度',
      estimatedCost: '{cost} / 张',
      estimatedCostPerRun: '{cost} / 次',
      estimatedCostTotal: '{cost}',
      estimatedCostToken: '预估 ~{cost}',
      tokenPricingNote: '提交时将按预估费用临时冻结额度，完成后按实际用量多退少补。',
      tokenAutoNote: '自动选择的尺寸或画质可能使最终费用高于或低于预估。',
      tokenGifNote: 'GIF 费用按单帧用量和请求帧数近似估算。',
      estimateUnavailable: '预估暂不可用，请刷新',
      tokenRatesSummary: '文本输入 {input}/M · 图片输入 {imageInput}/M · 图片输出 {imageOutput}/M',
      dimensionBounds: {
        invalid_number: '请输入有效的正整数像素宽高。',
        step_mismatch: '宽高须为 {step} 像素的整数倍（失焦后自动对齐）。',
        width_out_of_range: '宽度须在 {min} 至 {max} px 之间。',
        height_out_of_range: '高度须在 {min} 至 {max} px 之间。',
        min_pixels: '总像素面积不能低于 {min}（1:1 正方形最小为 {square} × {square}）。',
        max_pixels: '总像素面积不能超过 {max}。',
        aspect_ratio: '长宽比不能超过 {max}:1。',
      },
      uploadSource: '上传图片',
      promptPlaceholder: '描述想要生成的画面...',
      // Separate empty states describe an administrator-disabled studio and groups lacking image generation.
      studioDisabled: '创作台功能已关闭，请联系管理员开启。',
      noModelsAvailable: '暂无可用的图片生成模型，请联系管理员配置支持图片生成的分组。',
    },
    composer: {
      send: '发送',
      model: '模型',
      params: '参数',
      operation: '操作',
      selectModel: '选择模型',
      selectModelFirst: '请先选择模型。',
      // The automatic aspect ratio uses these labels in the parameter button and options.
      autoRatio: '自动比例',
      autoSize: '自动尺寸',
      viewRunDetails: '查看详情',
      dismissStatus: '关闭提示',
    },
    // Empty-canvas guidance includes example prompts that can populate the prompt input.
    empty: {
      title: '从一句描述开始',
      description: '在下方输入提示词生成图片，或上传图片后做图生图和局部重绘。',
      upload: '上传图片',
      examples: {
        poster: {
          label: '复古旅行海报',
          prompt:
            '一张 1970 年代风格的复古旅行海报，海边小镇，暖橙色夕阳，颗粒纸张质感，大号无衬线标题字',
        },
        product: {
          label: '产品棚拍图',
          prompt: '磨砂玻璃香水瓶的产品棚拍图，浅灰背景，柔和侧光，瓶身有细腻反光，构图简洁',
        },
        illustration: {
          label: '扁平插画',
          prompt: '一只在窗边看书的橘猫，扁平插画风格，低饱和配色，室内绿植，午后阳光',
        },
      },
    },
    operations: {
      generate: '文生图',
      edit: '图生图',
      inpaint: '局部重绘',
    },
    operationsDesc: {
      generate: '直接根据提示词生成图片',
      edit: '以画布中选中的图片为参考进行编辑',
      inpaint: '涂抹选中图片的区域并重新绘制',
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
      xhigh: '极高',
      max: '最高',
      low: '低',
      medium: '中',
      high: '高',
      auto: '自动',
      standard: '标准',
      hd: '高清',
    },
    complexities: {
      low: '低',
      medium: '中',
      high: '高',
    },
    backgrounds: {
      auto: '自动',
      opaque: '不透明',
      transparent: '透明',
    },
    styles: {
      vivid: '鲜明',
      natural: '自然',
    },
    inputFidelities: {
      low: '标准',
      high: '高保真',
    },
    thinkingLevels: {
      none: '无',
      minimal: '最少',
      low: '低',
      medium: '中',
      high: '高',
      xhigh: '极高',
      max: '最高',
    },
    canvas: {
      playGIF: '播放 GIF',
      stopGIF: '停止播放 GIF',
      gifReadOnly: 'GIF 可预览和下载；编辑请使用静态图片。',
      brushSize: '画笔粗细',
      shapeRound: '圆头笔迹',
      shapeSquare: '方头笔迹',
      // Box selection labels identify selection of canvas objects.
      boxSelect: '框选画布对象',
      // Painting controls distinguish drawing from pausing to pan or select another image.
      paintToggleOn: '开始涂抹',
      paintToggleOff: '暂停涂抹，移动视角',
      // Undo reverses the newest retained mask operation, including clearing
      // all strokes.
      undoMask: '撤销上一笔',
      clearMask: '清除全部涂抹',
      downloadSelected: '下载选中图片',
      removeSelected: '移除选中图片',
      reset: '清空画布',
      backToDashboard: '返回仪表盘',
      settings: '设置',
      // Inpaint selection guidance appears before an image is selected.
      inpaintPickHint: '点击画布中的一张图片，在其上涂抹要重绘的区域',
      // Reference selection guidance describes clicking an image or selecting several with a box.
      editPickHint: '点击图片选择参考图，或直接拖拽框选多张',
      // Mask guidance identifies the painted area sent for redrawing.
      maskPaintHint: '在图片上涂抹要重绘的区域，紫色部分会作为 mask 提交',
    },
    result: {
      actualCost: '实际费用：{cost}',
      estimatedUsage: '按估算用量结算',
      tokenUsage: '输入 {input} · 输出 {output} tokens',
      downloading: '下载图片中',
      missing: '素材缺失',
    },
    history: {
      noOutputs: '没有输出图片',
      title: '历史记录',
      elapsed: '已用时 {time}',
      toggle: '展开 / 收起历史记录',
      empty: '暂无创作记录。',
      importToCanvas: '导入到画布',
      download: '下载',
      copyPrompt: '复制提示词',
      promptCopied: '提示词已复制',
      reuseParams: '填入输入框',
      // Prompt availability refers to history stored by the submitting browser.
      promptUnavailable: '本机没有这次任务的提示词记录。',
      // Short parameter labels fit the history sidebar.
      params: {
        group: '分组',
        size: '尺寸',
        ratio: '比例',
        compression: '压缩',
        complexity: '复杂度',
        style: '风格',
        fidelity: '保真度',
        thinking: '思考',
        references: '参考图',
        count: '张数',
        tokens: 'Token',
      },
      clearData: '清空本机创作数据',
      clearSuccess: '本机创作数据已清空。',
      confirmClearTitle: '清空本机创作数据？',
      confirmClearMessage:
        '将永久删除本机保存的源图、mask、生成结果、画布场景、创作草稿和历史任务的提示词，并重置当前浏览器工作区。旧历史会从本机列表隐藏（任务元数据仍保留在服务端），后续任务进入新的工作区。已生成的图片无法找回。账户余额保持不变。',
    },
    status: {
      queued: '排队中',
      running: '生成中',
      provider_succeeded: '待结算',
      settlement_pending: '结算中',
      release_pending: '退款处理中',
      succeeded: '已成功',
      failed: '失败',
      cancelled: '已取消',
      result_lost: '结果丢失',
      submitting: '提交中',
    },
    diagnostics: {
      defaultTitle: '生成失败',
      defaultHint: '本次任务未扣费，请检查参数或稍后重试。',
      editInComposer: '填入输入框修改',
      codes: {
        CONTENT_POLICY_BLOCKED: {
          title: '内容触发安全审核',
          hint: '请调整提示词或更换参考图，避免暴力、裸露、真人肖像或受限主题后重试。',
        },
        COPYRIGHT_OR_RECITATION_BLOCKED: {
          title: '涉及版权或近似复刻限制',
          hint: '请改用原创画面描述，避免指定受版权保护的角色、作品或商标名称。',
        },
        MODEL_NO_IMAGE_RETURNED: {
          title: '模型未输出图片',
          hint: '模型仅返回了文字回复，建议补充具体的主体、构图与光线描述后重新提交。',
        },
        UNSUPPORTED_IMAGE_INPUT: {
          title: '输入图片不受支持',
          hint: '请确认参考图和遮罩为有效的 PNG、JPEG 或 WebP，且尺寸与比例在模型允许范围内。',
        },
        INVALID_REQUEST_PARAMS: {
          title: '请求参数不被接受',
          hint: '当前尺寸、格式或模型参数被上游拒绝，建议切换预设尺寸或默认参数后重试。',
        },
        RATE_LIMITED: {
          title: '通道繁忙或触发限流',
          hint: '当前分组请求较密集，本次未扣费，请稍等片刻后重试。',
        },
        UPSTREAM_UNAVAILABLE: {
          title: '上游模型服务暂不可用',
          hint: '上游接口超时或异常，预占额度已释放，请稍后重试或切换其他模型。',
        },
        IMAGE_DOWNLOAD_FAILED: {
          title: '结果图片拉取失败',
          hint: '上游返回的图片地址无法下载，本次未扣费，请重新提交生成。',
        },
        IMAGE_RESPONSE_TOO_LARGE: {
          title: '上游图片响应超过平台大小限制',
          hint: '本次未扣费。请降低分辨率，或选择模型支持的压缩格式。',
        },
        IMAGE_OUTPUT_TOO_LARGE: {
          title: '生成的图片文件过大',
          hint: '单张图片超过文件大小限制，本次未扣费。请降低分辨率或改用压缩格式。',
        },
        INVALID_IMAGE_RESPONSE: {
          title: '上游图片响应格式异常',
          hint: '无法从响应中读取图片结果，本次未扣费。若多次出现，请联系管理员。',
        },
        INVALID_IMAGE_OUTPUT: {
          title: '上游返回的图片数据损坏',
          hint: '返回的图片字节未通过格式校验，本次未扣费，请重试。',
        },
        RESULT_EXPIRED: {
          title: '临时结果已过期',
          hint: '图片未在临时保留期内保存到当前浏览器，服务端已清理临时副本且无法恢复。',
        },
      },
    },
    cropper: {
      title: '裁剪图片',
      hint: '拖动调整裁剪区域，裁剪结果仅保存在当前浏览器。',
      confirm: '确认裁剪',
      skip: '跳过裁剪',
    },
    error: {
      playGIFFailed: 'GIF 播放失败，请重试。',
      loadModelsFailed: '模型目录加载失败，请稍后重试。',
      noModel: '请先选择模型。',
      operationNotSupported: '所选模型不支持该操作。',
      promptTooLong: '提示词超过服务端允许的长度。',
      assetTooLarge: '图片超过服务端允许的大小或格式限制。',
      sourceRequired: '图生图 / 局部重绘至少需要一张源图。',
      maskRequired: '局部重绘需要 mask，请先选中图片并用画笔绘制要重绘的区域。',
      referenceLimit: '当前模型最多支持 {max} 张参考图。',
      unsupportedTokenPricing: 'Grok Imagine 需要按张或按次计费，请选择其他模型或联系管理员。',
      submitFailed: '提交生成失败，请重试。',
      historyFailed: '历史记录加载失败，请检查当前浏览器存储权限后重试。',
      workspaceUnavailable: '当前浏览器工作区不可用，请允许本站使用本地存储后重试。',
      clearFailed: '清空本机数据失败。',
      loadImageFailed: '图片加载失败。',
      quotaExceeded: '本地存储空间不足，请先下载备份素材。',
      dropInvalid: '无法识别拖入的历史图片。',
      dropUnsupported: '仅支持 PNG、JPEG 或 WebP 图片。',
      dropHistoryUnavailable: '历史图片已不在本机，无法拖入画布。',
    },
  },
}
